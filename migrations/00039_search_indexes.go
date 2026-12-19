package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// searchIndexes serve the search of runs (spec 018, FR-041): a delivery by its id without its source,
// a run by its trace, and the failed runs of 30 days whose error text is searched. Built concurrently,
// as the indexes of the journal: the runs keep coming while they build.
var searchIndexes = []struct{ name, create string }{
	{"deliveries_delivery_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS deliveries_delivery_idx ON deliveries (delivery_id)`},
	{"runs_trace_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_trace_idx ON runs (trace_id) WHERE trace_id <> ''`},
	{"runs_error_idx", `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_error_idx ON runs (received_at DESC) WHERE error <> ''`},
}

var searchIndexesMigration = goose.NewGoMigration(39,
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		for _, ix := range searchIndexes {
			if err := concurrently(ctx, db, ix.name, ix.create); err != nil {
				return err
			}
		}
		return nil
	}},
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		for i := len(searchIndexes) - 1; i >= 0; i-- {
			if _, err := db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+searchIndexes[i].name); err != nil {
				return fmt.Errorf("drop index %s: %w", searchIndexes[i].name, err)
			}
		}
		return nil
	}})
