package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// The covering index of the journal gets the columns of results (spec 004, S3a): the feed, the facets
// and the numbers filter and count by them without reading the table. The new index is built next to
// the old one, concurrently, and only then the old one goes: the journal reads one of them all along.
const (
	journalV1 = `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_journal_idx ON runs (received_at DESC, id DESC)
		INCLUDE (state, status, agent, scenario, connection, trigger_type, shadow, model, cost, cost_unknown,
		         tokens_in, tokens_out, started_at, finished_at, wait_ms, state_changed_at, failed_steps)`
	journalV2 = `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_journal_v2_idx ON runs (received_at DESC, id DESC)
		INCLUDE (state, status, agent, scenario, connection, trigger_type, shadow, model, cost, cost_unknown,
		         tokens_in, tokens_out, started_at, finished_at, wait_ms, state_changed_at, failed_steps,
		         outcome_id, outcome_polarity, outcome_source, eff_polarity, outcomes_declared)`
)

var outcomesIndex = goose.NewGoMigration(17,
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		return swapIndex(ctx, db, "runs_journal_v2_idx", journalV2, "runs_journal_idx")
	}},
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		return swapIndex(ctx, db, "runs_journal_idx", journalV1, "runs_journal_v2_idx")
	}})

// swapIndex builds index name and drops index old once the new one is valid.
func swapIndex(ctx context.Context, db *sql.DB, name, create, old string) error {
	if err := concurrently(ctx, db, name, create); err != nil {
		return err
	}
	// the old index goes only once the new one serves: never leave the journal without either
	var valid bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass($1) AND indisvalid)`,
		name).Scan(&valid); err != nil {
		return fmt.Errorf("check index %s: %w", name, err)
	}
	if !valid {
		return fmt.Errorf("index %s is not valid after its build", name)
	}
	if _, err := db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+old); err != nil {
		return fmt.Errorf("drop index %s: %w", old, err)
	}
	return nil
}
