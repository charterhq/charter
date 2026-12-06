package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// The tool events of an agent are read by agent and time (GET /v1/integrations/events and the refusals
// of the last 7 days). Built concurrently: the journal keeps taking events while it builds.
const toolEventsIndex = `CREATE INDEX CONCURRENTLY IF NOT EXISTS journal_events_tool_agent_idx ON journal_events (agent, at DESC)
	WHERE kind LIKE 'tool.%'`

var toolEvents = goose.NewGoMigration(22,
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		return concurrently(ctx, db, "journal_events_tool_agent_idx", toolEventsIndex)
	}},
	&goose.GoFunc{RunDB: func(ctx context.Context, db *sql.DB) error {
		if _, err := db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS journal_events_tool_agent_idx`); err != nil {
			return fmt.Errorf("drop index journal_events_tool_agent_idx: %w", err)
		}
		return nil
	}})
