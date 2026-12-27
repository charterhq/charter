package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

// A step has one row in its run, whichever core writes the plan first.
const draftsStep = `CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS drafts_step_idx ON drafts (run_id, step) WHERE step IS NOT NULL`

var changeStepsIndex = goose.NewGoMigration(93,
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		return concurrently(ctx, db, "drafts_step_idx", draftsStep)
	}},
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		return patiently(ctx, db, `DROP INDEX CONCURRENTLY IF EXISTS drafts_step_idx`)
	}})
