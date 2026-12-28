package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/tenant"
)

// UpdateReport is what this release would mean for the agents a database has: read before it takes the place of the one at
// work, on the schema that one made. Nothing here stops an agent from working but Limits.
type UpdateReport struct {
	// Agents and Drafts are how many were looked at.
	Agents, Drafts int
	// Held are agents a new version of which is not published before something in them is mended.
	Held []UpdateFinding
	// InGit are agents published from a repository whose files there are in a form that is gone.
	InGit []UpdateFinding
	// Broken are drafts with changes that do not load.
	Broken []UpdateFinding
	// Limits are agents whose runs of the last 30 days came near their token limit or went over it.
	Limits []TokenUse
}

// UpdateFinding is an agent or a draft and what is wrong with it.
type UpdateFinding struct {
	Org, Name string
	Problems  []string
}

// TokenUse is how the runs of 30 days stand to the limit the current version of the agent has.
type TokenUse struct {
	Org, Name          string
	Limit, Runs        int64
	Over, Near, Median int64
	Most               int64
}

// CheckUpdate reads the current versions, the drafts and the runs of every organization. check says what keeps files from
// loading; cap is the limit of the installation, 0 – none. It writes nothing.
func CheckUpdate(ctx context.Context, pool *pgxpool.Pool, check func([]PublishFile) []string, limit int64) (UpdateReport, error) {
	var out UpdateReport
	rows, err := pool.Query(tenant.System(ctx, tenant.Installation), `SELECT id, name FROM organizations ORDER BY name`)
	if err != nil {
		return out, err
	}
	type org struct {
		ID   uuid.UUID
		Name string
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[org])
	if err != nil {
		return out, err
	}
	for _, o := range orgs {
		name := o.Name
		if len(orgs) == 1 {
			name = ""
		}
		octx := tenant.With(ctx, o.ID)
		if err := pgx.BeginTxFunc(octx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			for _, look := range []func() error{
				func() error { return out.agents(octx, tx, name, check) },
				func() error { return out.drafts(octx, tx, name, check) },
				func() error { return out.limits(octx, tx, name, limit) },
			} {
				if err := look(); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (u *UpdateReport) agents(ctx context.Context, tx pgx.Tx, org string, check func([]PublishFile) []string) error {
	rows, err := tx.Query(ctx, `SELECT name FROM agents WHERE org_id = charter_org() ORDER BY name`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		cur, err := currentOf(ctx, tx, name)
		if errors.Is(err, ErrNoVersion) {
			continue
		}
		if err != nil {
			return err
		}
		u.Agents++
		if !cur.HasFiles {
			continue
		}
		files, err := storedFiles(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		f := UpdateFinding{Org: org, Name: name + " " + cur.Version}
		if f.Problems = check(draft.Upgrade(files)); len(f.Problems) > 0 {
			u.Held = append(u.Held, f)
		} else if !commitSHA.MatchString(cur.GitSHA) {
			continue
		} else if f.Problems = check(files); len(f.Problems) > 0 { // what is pushed there is read as it is written
			u.InGit = append(u.InGit, f)
		}
	}
	return nil
}

func (u *UpdateReport) drafts(ctx context.Context, tx pgx.Tx, org string, check func([]PublishFile) []string) error {
	rows, err := tx.Query(ctx, `SELECT o.id, o.title, o.state, v.package #>> '{object,schema}' FROM objects o
		JOIN LATERAL (SELECT package FROM agent_versions WHERE agent = o.agent AND org_id = o.org_id AND applied_at IS NOT NULL
			ORDER BY applied_at DESC LIMIT 1) v ON true
		WHERE o.org_id = charter_org() AND o.archived_at IS NULL AND v.package #>> '{object,schema}' LIKE '%x-charter-files%' ORDER BY o.title, o.id`)
	if err != nil {
		return err
	}
	type row struct {
		ID     uuid.UUID
		Title  string
		State  map[string]any
		Schema string
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return err
	}
	for _, r := range list {
		fields, err := object.Fields(json.RawMessage(r.Schema))
		if err != nil {
			return fmt.Errorf("draft %s: %w", r.ID, err)
		}
		changes := changesOf(objectRow{Fields: fields, State: r.State})
		if len(changes) == 0 {
			continue
		}
		u.Drafts++
		link, err := linkOf(ctx, tx, r.ID)
		if err != nil {
			return err
		}
		w, name := draftWork{}, r.Title
		if link != nil {
			if w, err = workOn(ctx, tx, link); err != nil {
				return err
			}
			name = link.Agent + ", its draft"
		}
		f := UpdateFinding{Org: org, Name: name}
		if files, err := w.whole(changes); err != nil {
			f.Problems = []string{err.Error()}
		} else {
			f.Problems = check(files)
		}
		if link != nil { // of the version it stands on Held has told
			before := check(w.base)
			f.Problems = slices.DeleteFunc(f.Problems, func(p string) bool { return slices.Contains(before, p) })
		}
		if len(f.Problems) > 0 {
			u.Broken = append(u.Broken, f)
		}
	}
	return nil
}

func (u *UpdateReport) limits(ctx context.Context, tx pgx.Tx, org string, limit int64) error {
	rows, err := tx.Query(ctx, `
		SELECT $2, r.agent || ' ' || v.version, b.lim, count(*), count(*) FILTER (WHERE t.n > b.lim), count(*) FILTER (WHERE t.n > b.lim / 2),
		       percentile_disc(0.5) WITHIN GROUP (ORDER BY t.n), max(t.n)
		FROM runs r
		JOIN LATERAL (SELECT version, package FROM agent_versions WHERE agent = r.agent AND org_id = r.org_id AND applied_at IS NOT NULL
			ORDER BY applied_at DESC LIMIT 1) v ON true
		CROSS JOIN LATERAL (SELECT least((v.package #>> '{agent,spec,budgets,max_tokens_per_run}')::bigint, nullif($1::bigint, 0)) AS lim) b
		CROSS JOIN LATERAL (SELECT r.tokens_in::bigint + r.tokens_out AS n) t
		WHERE r.org_id = charter_org() AND r.received_at > now() - interval '30 days' AND t.n > 0 AND b.lim > 0
		GROUP BY r.agent, v.version, b.lim HAVING count(*) FILTER (WHERE t.n > b.lim / 2) > 0
		ORDER BY 5 DESC, 8 DESC, 2`, limit, org)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TokenUse])
	u.Limits = append(u.Limits, list...)
	return err
}

// Write tells the report to people.
func (u UpdateReport) Write(w io.Writer) error {
	var b strings.Builder
	at := func(org, name string) string {
		if org != "" {
			return name + " (" + org + ")"
		}
		return name
	}
	list := func(title string, fs []UpdateFinding) {
		if len(fs) == 0 {
			return
		}
		b.WriteString("\n" + title + "\n")
		for _, f := range fs {
			b.WriteString("  " + at(f.Org, f.Name) + "\n")
			for _, p := range f.Problems {
				b.WriteString("    - " + strings.ReplaceAll(p, "\n", " ") + "\n")
			}
		}
	}
	fmt.Fprintf(&b, "%d agents and %d drafts with changes are read. Nothing is changed.\n", u.Agents, u.Drafts)
	list("These agents go on working. A new version of them is published once this is mended:", u.Held)
	list("These agents go on working. Their files in Git have to be brought to the form of this release before the next push:", u.InGit)
	list("These drafts do not load any more. Their owners mend them before a publication:", u.Broken)
	if len(u.Limits) > 0 {
		b.WriteString("\nThe token limit stops a run that goes over it. Runs of the last 30 days, by the limit of today:\n")
		for _, l := range u.Limits {
			what := "over it"
			if l.Over == 0 {
				what = "over half of it: they may read less"
				l.Over = l.Near
			}
			fmt.Fprintf(&b, "  %s: limit %d, %d of %d runs %s; half of the runs take up to %d, the largest %d\n", at(l.Org, l.Name), l.Limit, l.Over, l.Runs, what, l.Median, l.Most)
		}
	}
	if len(u.Held)+len(u.InGit)+len(u.Broken)+len(u.Limits) == 0 {
		b.WriteString("Nothing here stands in the way of the update.\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
