package journal

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/charterhq/charter/internal/access"
)

// facetTop is how many values of a field come with their counts; the rest is one number.
const facetTop = 20

// facetParallel is how many counts run at once: the pool of the journal has 4 connections.
const facetParallel = 2

// Value is a value of a field with the runs that have it.
type Value struct {
	Value string  `json:"value"`
	Count int64   `json:"count"`
	Label *string `json:"label"` // the label of a result (a later slice)
}

// Facet are the top values of a field and the count of the rest.
type Facet struct {
	Values []Value `json:"values"`
	Other  int64   `json:"other"`
}

// Facets are the values of the fields with their counts.
type Facets struct {
	Fields map[string]Facet `json:"fields"`
}

// FacetsRequest names the fields (all when empty) and a search in their values.
type FacetsRequest struct {
	Filter Filter
	Fields []string
	Q      string
}

// Facets counts the values of each field over the runs of the window with every filter except the
// field's own; the values a person picked always come, with zero too.
func (j *Reader) facets(ctx context.Context, req FacetsRequest) (Facets, error) {
	names := req.Fields
	if len(names) == 0 {
		names = FacetFields
	}
	for _, n := range names {
		if !slices.Contains(FacetFields, n) {
			return Facets{}, bad("bad_filter", "unknown field %q", n)
		}
	}
	out := Facets{Fields: map[string]Facet{}}
	results := make([]Facet, len(names))
	// the stuck runs once, before the counts run in parallel
	var stuck []string
	if err := j.read(ctx, func(tx pgx.Tx) (err error) { stuck, err = j.stuck(ctx, tx); return err }); err != nil {
		return out, err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(facetParallel)
	for i, name := range names {
		g.Go(func() error {
			f, err := j.facet(gctx, req, name, stuck)
			results[i] = f
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return out, err
	}
	for i, name := range names {
		out.Fields[name] = results[i]
	}
	return out, nil
}

func (j *Reader) facet(ctx context.Context, req FacetsRequest, name string, stuck []string) (Facet, error) {
	f := Facet{Values: []Value{}}
	q := &query{}
	col := fields[name]
	switch name {
	case "category":
		col = categoryExpr(q, stuck)
	case "error":
		col = "(CASE WHEN " + errorExpr + " THEN 'true' ELSE 'false' END)"
	}
	cond := req.Filter.where(q, stuck, name)
	if nullable[name] {
		cond += " AND " + col + " IS NOT NULL"
	}
	if req.Q != "" {
		cond += " AND strpos(lower(" + col + "), " + q.arg(strings.ToLower(req.Q)) + ") > 0"
	}
	var all []Value
	err := j.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+col+` AS v, count(*) AS n FROM runs r WHERE `+cond+` GROUP BY 1 ORDER BY n DESC, v`, q.args...)
		if err != nil {
			return err
		}
		all, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Value, error) {
			var v Value
			return v, row.Scan(&v.Value, &v.Count)
		})
		return err
	})
	if err != nil {
		return f, err
	}
	picked := append(slices.Clone(req.Filter.In[name]), req.Filter.Out[name]...)
	if name == "error" && req.Filter.Error != nil {
		picked = []string{map[bool]string{true: "true", false: "false"}[*req.Filter.Error]}
	}
	// the top values, then the picked ones that are not among them, with their counts or zero
	var total int64
	for i, v := range all {
		total += v.Count
		if i < facetTop {
			f.Values = append(f.Values, v)
		}
	}
	for _, p := range picked {
		if slices.ContainsFunc(f.Values, func(v Value) bool { return v.Value == p }) {
			continue
		}
		v := Value{Value: p}
		if k := slices.IndexFunc(all, func(v Value) bool { return v.Value == p }); k >= 0 {
			v.Count = all[k].Count
		}
		f.Values = append(f.Values, v)
	}
	f.Other = total
	for _, v := range f.Values {
		f.Other -= v.Count
	}
	if name == "outcome" && len(f.Values) > 0 {
		err := j.read(ctx, func(tx pgx.Tx) error {
			all, err := j.outcomeLabels(ctx, tx)
			if err != nil {
				return err
			}
			// the words of agents out of the scope do not name a value
			if req.Filter.scope != nil {
				var a access.Args
				rows, err := tx.Query(ctx, `SELECT sa.name FROM agents sa WHERE `+access.AgentSeen("sa", a.Arg, *req.Filter.scope), a...)
				if err != nil {
					return err
				}
				seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				mine := map[string]map[string]string{}
				for _, a := range seen {
					if m, ok := all[a]; ok {
						mine[a] = m
					}
				}
				all = mine
			}
			facetLabels(all, f.Values)
			return nil
		})
		if err != nil {
			return f, err
		}
	}
	if name == "owner" && len(f.Values) > 0 {
		err := j.read(ctx, func(tx pgx.Tx) error {
			ids := make([]string, len(f.Values))
			for i, v := range f.Values {
				ids[i] = v.Value
			}
			rows, err := tx.Query(ctx, `SELECT id::text, username FROM accounts WHERE id::text = ANY($1)`, ids)
			if err != nil {
				return err
			}
			defer rows.Close()
			names := map[string]string{}
			for rows.Next() {
				var id, n string
				if err := rows.Scan(&id, &n); err != nil {
					return err
				}
				names[id] = n
			}
			for i := range f.Values {
				if n, ok := names[f.Values[i].Value]; ok {
					f.Values[i].Label = &n
				}
			}
			return rows.Err()
		})
		if err != nil {
			return f, err
		}
	}
	return f, nil
}
