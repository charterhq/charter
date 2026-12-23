package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// journalIndexes are the indexes of the journal, in the order they are built. Built concurrently: an
// installation with a long history keeps taking runs while they build.
var journalIndexes = []struct{ name, create string }{
	{"runs_journal_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_journal_idx ON runs (received_at DESC, id DESC)
		INCLUDE (state, status, agent, scenario, connection, trigger_type, shadow, model, cost, cost_unknown,
		         tokens_in, tokens_out, started_at, finished_at, wait_ms, state_changed_at, failed_steps)`},
	{"runs_updated_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_updated_idx ON runs (updated_at)`},
	{"runs_open_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_open_idx ON runs (state_changed_at) WHERE state <> 'done'`},
	// a run has at most one open stage
	{"run_steps_one_running_idx", `CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS run_steps_one_running_idx ON run_steps (run_id)
		WHERE kind = 'stage' AND status = 'running'`},
	{"journal_events_run_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS journal_events_run_idx ON journal_events (run_id) WHERE run_id IS NOT NULL`},
	{"journal_events_at_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS journal_events_at_idx ON journal_events (at)`},
}

var indexes = goose.NewGoMigration(14,
	&goose.GoFunc{RunDB: createJournalIndexes},
	&goose.GoFunc{RunDB: dropJournalIndexes})

// createJournalIndexes builds the indexes of the journal that are missing.
func createJournalIndexes(ctx context.Context, db *sql.DB) error {
	for _, ix := range journalIndexes {
		if err := concurrently(ctx, db, ix.name, ix.create); err != nil {
			return err
		}
	}
	return nil
}

// concurrently builds an index without locking writes; an index a killed build left invalid is dropped
// first – IF NOT EXISTS would keep it as it is.
func concurrently(ctx context.Context, db *sql.DB, name, create string) error {
	var invalid bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass($1) AND NOT indisvalid)`,
		name).Scan(&invalid)
	if err != nil {
		return fmt.Errorf("check index %s: %w", name, err)
	}
	if invalid {
		if err := patiently(ctx, db, `DROP INDEX CONCURRENTLY IF EXISTS `+name); err != nil {
			return fmt.Errorf("drop invalid index %s: %w", name, err)
		}
	}
	if err := patiently(ctx, db, create); err != nil {
		return fmt.Errorf("create index %s: %w", name, err)
	}
	return nil
}

// patiently runs a statement that works concurrently without the bound of the wait for a lock: it waits for the
// transactions before it and holds nobody up, and cut in the middle it would leave an invalid index.
func patiently(ctx context.Context, db *sql.DB, stmt string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SET lock_timeout = 0`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `RESET lock_timeout`) }()
	_, err = conn.ExecContext(ctx, stmt)
	return err
}

func dropJournalIndexes(ctx context.Context, db *sql.DB) error {
	for i := len(journalIndexes) - 1; i >= 0; i-- {
		if _, err := db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+journalIndexes[i].name); err != nil {
			return fmt.Errorf("drop index %s: %w", journalIndexes[i].name, err)
		}
	}
	return nil
}
