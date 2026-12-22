package journal

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
)

// SearchKinds are what the search finds, in the order of the answer.
var SearchKinds = []string{"objects", "runs"}

// searchWindow is how far back a run is found by anything but its id.
const searchWindow = 30 * 24 * time.Hour

// searchErrors is how many of the newest failed runs the scope sees have their error text searched:
// a full pass over 30 days of an installation where a third of the runs fail is past the budget of the
// palette (100 ms); an older failed run is found by its id, key, delivery or trace.
const searchErrors = 20_000

// searchLimit is how many of each kind the search returns.
const searchLimit = 8

// Search is what a query found, by kind; a kind not asked for is nil and is not in the JSON, a kind
// asked for is a list, empty when nothing is found.
type Search struct {
	Objects []SearchObject
	Runs    []SearchRun
}

func (s Search) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	if s.Objects != nil {
		out["objects"] = s.Objects
	}
	if s.Runs != nil {
		out["runs"] = s.Runs
	}
	return json.Marshal(out)
}

// SearchObject is an object the query found.
type SearchObject struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Stage     string    `json:"stage"`
	UpdatedAt time.Time `json:"updated_at"`
	Archived  bool      `json:"archived"`
}

// SearchRun is a run the query found; Match says by what: id, object_key, delivery_id, trace_id, error.
type SearchRun struct {
	ID         string    `json:"id"`
	Agent      string    `json:"agent"`
	Scenario   string    `json:"scenario"`
	State      string    `json:"state"`
	Status     string    `json:"status"`
	ReceivedAt time.Time `json:"received_at"`
	ObjectKey  string    `json:"object_key"`
	Error      string    `json:"error"`
	Match      string    `json:"match"`
}

// Search finds what the scope sees by q: objects by their id or a part of their title; runs by their
// id, and of 30 days by the key of their object, the id of their delivery, their trace or a part of
// their error (among the searchErrors newest failed ones). q is 2 to 200
// characters after trimming; kinds are of SearchKinds, empty – all of them. It reads within the
// times of the search (SearchAcquireTimeout, SearchQueryTimeout): the palette asks on every key and
// must not hold the journal.
func (s *Scoped) Search(ctx context.Context, q string, kinds []string) (Search, error) {
	q = strings.TrimSpace(q)
	if n := utf8.RuneCountInString(q); n < 2 || n > 200 {
		return Search{}, bad("bad_query", "q is from 2 to 200 characters")
	}
	if len(kinds) == 0 {
		kinds = SearchKinds
	}
	want := map[string]bool{}
	for _, k := range kinds {
		if !slices.Contains(SearchKinds, k) {
			return Search{}, bad("bad_kind", "unknown kind %q", k)
		}
		want[k] = true
	}
	var out Search
	err := s.j.readWithin(s.plan(ctx), s.j.opt.SearchAcquireTimeout, s.j.opt.SearchQueryTimeout, func(tx pgx.Tx) error {
		if want["objects"] {
			objs, err := s.searchObjects(ctx, tx, q)
			if err != nil {
				return err
			}
			out.Objects = append([]SearchObject{}, objs...)
		}
		if want["runs"] {
			runs, err := s.searchRuns(ctx, tx, q)
			if err != nil {
				return err
			}
			out.Runs = append([]SearchRun{}, runs...)
		}
		return nil
	})
	return out, err
}

// searchObjects: an object whose id is q, then by title – the same, starting with q, a word starting
// with q, q anywhere; within a rank the newer first. An archived object only by its id. Case is folded
// by lower() of the database, so a database with a C locale folds only Latin letters.
func (s *Scoped) searchObjects(ctx context.Context, tx pgx.Tx, q string) ([]SearchObject, error) {
	var qy query
	var id *uuid.UUID
	if u, err := uuid.Parse(q); err == nil {
		id = &u
	}
	pid, pq := qy.arg(id), qy.arg(q)
	sql := `SELECT o.id::text, o.agent, o.key, o.title, o.stage, o.updated_at, o.archived_at IS NOT NULL
		FROM objects o JOIN agents a ON a.name = o.agent AND a.org_id = o.org_id
		WHERE (o.id = ` + pid + `::uuid OR o.archived_at IS NULL AND strpos(lower(o.title), lower(` + pq + `)) > 0)
		  AND ` + access.ObjectSeen("o", qy.arg, s.scope) + `
		ORDER BY CASE WHEN o.id = ` + pid + `::uuid THEN 0
		              WHEN lower(o.title) = lower(` + pq + `) THEN 1
		              WHEN starts_with(lower(o.title), lower(` + pq + `)) THEN 2
		              WHEN position(' ' || lower(` + pq + `) in ' ' || lower(o.title)) > 0 THEN 3
		              ELSE 4 END, o.updated_at DESC, o.id
		LIMIT ` + qy.arg(searchLimit)
	rows, err := tx.Query(ctx, sql, qy.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SearchObject, error) {
		var o SearchObject
		err := r.Scan(&o.ID, &o.Agent, &o.Key, &o.Title, &o.Stage, &o.UpdatedAt, &o.Archived)
		return o, err
	})
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// searchRuns: a run whose id is q, at any age; of the last 30 days the runs whose object key, delivery
// id or trace is q and, among the searchErrors newest failed ones, those whose error holds q, in
// either case. Each field is read through its own
// index (runs_object_idx agent by agent seen, deliveries_delivery_idx, runs_trace_idx, runs_org_error_idx);
// a run found by several fields says the first of them. The newest first, the error cut to 200
// characters. The scope sees the runs of the agents it owns, as the journal; bodies of steps are not
// searched.
func (s *Scoped) searchRuns(ctx context.Context, tx pgx.Tx, q string) ([]SearchRun, error) {
	var qy query
	var id *uuid.UUID
	if u, err := uuid.Parse(q); err == nil {
		id = &u
	}
	seen := access.AgentSeen("sa", qy.arg, s.scope)
	agents := "(SELECT sa.name FROM agents sa WHERE " + seen + ")"
	// a run of the organization of the scope: an agent of the same name in another one is not it
	inOrg := " AND r.org_id = " + qy.arg(s.scope.Org()) + "::uuid"
	pid, pq, since, lim := qy.arg(id), qy.arg(q), qy.arg(time.Now().Add(-searchWindow)), qy.arg(searchLimit)
	// ILIKE reads the errors twice as fast as strpos(lower()); q is escaped so % and _ are letters
	like := qy.arg("%" + likeEscaper.Replace(q) + "%")
	// the newest failed runs the scope sees: the platform reads runs_org_error_idx; an owner reads each of
	// its agents through runs_agent_idx, the cap shared between them, so the failed runs of the other
	// agents are not read and thrown away
	capN := qy.arg(searchErrors)
	// an error may repeat what was said: that of a talk of another person is neither searched nor shown
	open := access.RunOpen("r", qy.arg, s.scope)
	var failed string
	if s.scope.Admin() {
		failed = `SELECT r.id, r.received_at, r.error FROM runs r WHERE r.error <> '' AND r.received_at > ` + since + `
		AND ` + access.RowSeen("r", qy.arg, s.scope) + ` ORDER BY r.received_at DESC LIMIT ` + capN + `::int`
	} else {
		failed = `SELECT f.* FROM ` + agents + ` a, LATERAL (SELECT r.id, r.received_at, r.error FROM runs r
			WHERE r.agent = a.name` + inOrg + ` AND r.received_at > ` + since + ` AND r.error <> '' AND ` + open + `
			ORDER BY r.received_at DESC LIMIT ` + capN + `::int / greatest(1, (SELECT count(*) FROM ` + agents + ` c))) f`
	}
	sql := `WITH hits AS (
		  (SELECT r.id, 0 AS p, 'id' AS match FROM runs r WHERE r.id = ` + pid + `::uuid AND r.agent IN ` + agents + inOrg + `)
		  UNION ALL
		  (SELECT k.id, 1, 'object_key' FROM ` + agents + ` a, LATERAL (
		     SELECT r.id, r.received_at FROM runs r WHERE r.agent = a.name` + inOrg + ` AND r.object_key = ` + pq + `
		     AND r.received_at > ` + since + ` ORDER BY r.received_at DESC LIMIT ` + lim + `) k ORDER BY k.received_at DESC LIMIT ` + lim + `)
		  UNION ALL
		  (SELECT r.id, 2, 'delivery_id' FROM deliveries d JOIN runs r ON r.id = d.run_id WHERE d.delivery_id = ` + pq + `
		     AND r.agent IN ` + agents + inOrg + ` AND r.received_at > ` + since + ` ORDER BY r.received_at DESC LIMIT ` + lim + `)
		  UNION ALL
		  (SELECT r.id, 3, 'trace_id' FROM runs r WHERE r.trace_id <> '' AND r.trace_id = lower(` + pq + `) AND r.agent IN ` + agents + inOrg + `
		     AND r.received_at > ` + since + ` ORDER BY r.received_at DESC LIMIT ` + lim + `)
		  UNION ALL
		  (SELECT e.id, 4, 'error' FROM (` + failed + `) e
		   WHERE e.error ILIKE ` + like + ` ORDER BY e.received_at DESC LIMIT ` + lim + `)),
		best AS (SELECT DISTINCT ON (id) id, match FROM hits ORDER BY id, p)
		SELECT r.id::text, r.agent, r.scenario, r.state, r.status, r.received_at, r.object_key, CASE WHEN ` + open + ` THEN left(r.error, 200) ELSE '' END, b.match
		FROM best b JOIN runs r ON r.id = b.id
		ORDER BY r.received_at DESC, r.id LIMIT ` + lim
	rows, err := tx.Query(ctx, sql, qy.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SearchRun, error) {
		var x SearchRun
		err := r.Scan(&x.ID, &x.Agent, &x.Scenario, &x.State, &x.Status, &x.ReceivedAt, &x.ObjectKey, &x.Error, &x.Match)
		return x, err
	})
}
