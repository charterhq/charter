package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// A run belongs to an organization by a column of its own (spec 022, S1): the feed and the numbers of
// the journal read one organization through the covering index with org_id first, and the policy of
// the table keeps a query that forgot its organization to the rows of the label of its connection.
// The column comes with the default organization, the only one so far: no row is rewritten. The
// indexes are built next to the old ones, concurrently, as in 00017.
const (
	runsOrgJournal = `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_org_journal_idx ON runs (org_id, received_at DESC, id DESC)
		INCLUDE (state, status, agent, scenario, connection, trigger_type, shadow, model, cost, cost_unknown,
		         tokens_in, tokens_out, started_at, finished_at, wait_ms, state_changed_at, failed_steps,
		         outcome_id, outcome_polarity, outcome_source, eff_polarity, outcomes_declared)`
	runsOrgError = `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_org_error_idx ON runs (org_id, received_at DESC) WHERE error <> ''`
	runsError    = `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_error_idx ON runs (received_at DESC) WHERE error <> ''`

	// orgPolicy is the policy of a table of an organization: the rows of the organization of the
	// label, or every row over every organization (charter_system first: no organization is looked for)
	orgPolicy = `(SELECT charter_system()) OR org_id = (SELECT charter_org())`
)

var runsOrg = goose.NewGoMigration(52,
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		if err := inTx(ctx, db,
			`ALTER TABLE runs ADD COLUMN IF NOT EXISTS org_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000001'`,
			`ALTER TABLE runs ALTER COLUMN org_id SET DEFAULT charter_org()`,
			`ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_org_id_fkey`,
			`ALTER TABLE runs ADD CONSTRAINT runs_org_id_fkey FOREIGN KEY (org_id) REFERENCES organizations (id) ON DELETE RESTRICT NOT VALID`,
		); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `ALTER TABLE runs VALIDATE CONSTRAINT runs_org_id_fkey`); err != nil {
			return fmt.Errorf("validate runs_org_id_fkey: %w", err)
		}
		if err := swapIndex(ctx, db, "runs_org_journal_idx", runsOrgJournal, "runs_journal_v2_idx"); err != nil {
			return err
		}
		if err := swapIndex(ctx, db, "runs_org_error_idx", runsOrgError, "runs_error_idx"); err != nil {
			return err
		}
		return inTx(ctx, db,
			`DROP POLICY IF EXISTS runs_org ON runs`,
			`CREATE POLICY runs_org ON runs FOR ALL USING (`+orgPolicy+`) WITH CHECK (`+orgPolicy+`)`,
			`ALTER TABLE runs ENABLE ROW LEVEL SECURITY`,
			`ALTER TABLE runs FORCE ROW LEVEL SECURITY`,
		)
	}},
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		// without the column the runs of two organizations are one heap: down only while there is one
		var orgs int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM organizations`).Scan(&orgs); err != nil {
			return err
		}
		if orgs > 1 {
			return fmt.Errorf("runs of %d organizations: down to before 00052 keeps one organization only", orgs)
		}
		if err := inTx(ctx, db,
			`ALTER TABLE runs NO FORCE ROW LEVEL SECURITY`,
			`ALTER TABLE runs DISABLE ROW LEVEL SECURITY`,
			`DROP POLICY IF EXISTS runs_org ON runs`,
		); err != nil {
			return err
		}
		if err := swapIndex(ctx, db, "runs_journal_v2_idx", journalV2, "runs_org_journal_idx"); err != nil {
			return err
		}
		if err := swapIndex(ctx, db, "runs_error_idx", runsError, "runs_org_error_idx"); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `ALTER TABLE runs DROP COLUMN IF EXISTS org_id`)
		return err
	}})

// inTx runs statements in one transaction.
func inTx(ctx context.Context, db *sql.DB, stmts ...string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return tx.Commit()
}
