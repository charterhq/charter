package access_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// hotPaths are the queries of the hot paths of the core in the shape the code sends them (spec 022,
// T034): the keys of agents end with org_id, the policies add the organization, and each still has an
// index to read – never the whole table.
var hotPaths = map[string]string{
	"accept: a repeated delivery": `SELECT run_id FROM deliveries WHERE agent = 'a' AND connection = 'c' AND source = 's' AND delivery_id = 'd'`,
	"accept: idempotency":         `SELECT run_id FROM idempotency WHERE key = 'k'`,
	"step: the run and its version": `SELECT r.id, v.version FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE r.id = '00000000-0000-4000-8000-000000000001'`,
	"publication: the latest version": `SELECT id, version FROM agent_versions WHERE agent = 'a' AND applied_at IS NOT NULL
		ORDER BY applied_at DESC LIMIT 1`,
	"publication: a version":     `SELECT id FROM agent_versions WHERE agent = 'a' AND version = '1.0.0'`,
	"switches":                   `SELECT state FROM switches WHERE agent = 'a' AND connection = 'c'`,
	"objects of an agent":        `SELECT stage, count(*) FROM objects WHERE agent = 'a' AND archived_at IS NULL GROUP BY stage`,
	"an object by its key":       `SELECT id FROM objects WHERE agent = 'a' AND connection = 'c' AND key = 'k'`,
	"an access of an agent":      `SELECT id FROM integration_accesses WHERE agent = 'a' AND integration = 'i'`,
	"tool events of an agent":    `SELECT id FROM journal_events WHERE kind LIKE 'tool.%' AND agent = 'a' ORDER BY at DESC LIMIT 50`,
	"search: a delivery":         `SELECT r.id FROM deliveries d JOIN runs r ON r.id = d.run_id WHERE d.delivery_id = 'd'`,
	"journal: the feed of a day": `SELECT r.id FROM runs r WHERE r.org_id = charter_default_org() AND r.received_at > now() - interval '1 day' ORDER BY r.received_at DESC, r.id DESC LIMIT 50`,
	"steps of a run":             `SELECT seq FROM run_steps WHERE run_id = '00000000-0000-4000-8000-000000000001'`,
	"an agent by name":           `SELECT owner_id FROM agents WHERE name = 'a'`,
}

// Under the role of the core (the policies apply) and under the owner of the schema (they do not),
// every hot path reads an index: with sequential scans priced out, a plan that still scans a table has
// no index for the query.
func TestHotPathsReadIndexes(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	for role, pool := range map[string]*pgxpool.Pool{"core": app, "owner": owner} {
		for name, q := range hotPaths {
			if plan := explain(t, pool, q); strings.Contains(plan, "Seq Scan") {
				t.Errorf("%s as %s scans a table:\n%s", name, role, plan)
			}
		}
	}
}

func explain(t *testing.T, pool *pgxpool.Pool, q string) string {
	t.Helper()
	ctx := tenant.With(context.Background(), tenant.DefaultOrg)
	var plan []string
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN (COSTS OFF) `+q)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return strings.Join(plan, "\n")
}

var _ = context.Background
