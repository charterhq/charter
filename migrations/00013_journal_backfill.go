package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pressly/goose/v3"
)

// backfillBatch is how many runs one transaction of the backfill walks.
const backfillBatch = 10000

// The summary columns of runs recorded before the journal, from usage, envelope and waits. Batches
// of the primary key, each its own transaction: a long history does not hold one huge transaction,
// and a second run walks the key again and skips the rows already filled (state_changed_at is set).
// steps stays NULL: the run was recorded before the journal. Down is empty: the columns go with
// 00012.
var backfill = goose.NewGoMigration(13, &goose.GoFunc{RunDB: backfillRuns}, nil)

func backfillRuns(ctx context.Context, db *sql.DB) error {
	cursor := "00000000-0000-0000-0000-000000000000"
	for {
		// an open wait counts nothing: the engine adds it when the run leaves approving
		err := db.QueryRowContext(ctx, `
			WITH batch AS (SELECT id FROM runs WHERE id > $1::uuid ORDER BY id LIMIT $2),
			filled AS (
				UPDATE runs r SET
					tokens_in        = coalesce((r.usage->>'input_tokens')::numeric, 0),
					tokens_out       = coalesce((r.usage->>'output_tokens')::numeric, 0),
					tokens_cached    = coalesce((r.usage->>'cached_tokens')::numeric, 0),
					tokens_reasoning = coalesce((r.usage->>'reasoning_tokens')::numeric, 0),
					tool_calls       = coalesce((r.usage->>'tool_calls')::numeric, 0),
					tool_errors      = coalesce((r.usage->>'tool_errors')::numeric, 0),
					cost             = coalesce((r.usage->>'cost')::double precision, 0),
					cost_unknown     = coalesce((r.usage->>'cost_unknown')::bool, false),
					model            = coalesce(r.usage->>'model', ''),
					provider         = coalesce(r.usage->>'provider', ''),
					finish_reason    = coalesce(r.usage->>'finish_reason', ''),
					trigger_type     = coalesce(r.envelope->'trigger'->>'type', ''),
					shadow           = coalesce((r.envelope->>'shadow')::bool, false),
					wait_ms          = (SELECT coalesce(sum(extract(epoch FROM w.resolved_at - w.created_at) * 1000), 0)
					                    FROM waits w
					                    WHERE w.run_id = r.id AND w.kind = 'approval' AND w.resolved_at IS NOT NULL),
					state_changed_at = r.updated_at
				FROM batch b
				WHERE r.id = b.id AND r.state_changed_at IS NULL)
			SELECT id::text FROM batch ORDER BY id DESC LIMIT 1`, cursor, backfillBatch).Scan(&cursor)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("backfill runs after %s: %w", cursor, err)
		}
	}
}
