package journal

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// stuckCache is how long the list of stuck runs is reused: one screen asks for the feed, the facets
// and the numbers at once.
const stuckCache = 2 * time.Second

// deadlineSlack is how long after the deadline of an approval the run counts as stuck: the job of the
// deadline needs a moment to be taken.
const deadlineSlack = 60 * time.Second

type stuckList struct {
	mu  sync.Mutex
	at  time.Time
	ids []string
}

// stuck are the ids of runs that are stuck now: waiting for an approval more than 60s past its
// deadline; or not finished, not waiting for an approval, with no change of stage for longer than
// RescueAfter and no job of a step in the queue of the core.
func (j *Reader) stuck(ctx context.Context, tx pgx.Tx) ([]string, error) {
	j.stuckIDs.mu.Lock()
	defer j.stuckIDs.mu.Unlock()
	if j.stuckIDs.ids != nil && time.Since(j.stuckIDs.at) < stuckCache {
		return j.stuckIDs.ids, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT r.id::text FROM runs r
		LEFT JOIN LATERAL (SELECT w.deadline FROM waits w
		                   WHERE w.run_id = r.id AND w.kind = 'approval' AND w.state = 'open' LIMIT 1) w ON true
		WHERE r.state <> 'done' AND (
		      w.deadline < now() - $1::interval
		   OR (w.deadline IS NULL AND r.state_changed_at < now() - $2::interval
		       AND NOT EXISTS (SELECT 1 FROM river_job j
		                       WHERE j.kind = 'charter_run_step' AND j.args @> jsonb_build_object('run_id', r.id::text)
		                         AND j.state IN ('available', 'scheduled', 'running', 'retryable'))))`,
		deadlineSlack.String(), j.opt.RescueAfter.String())
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []string{}
	}
	j.stuckIDs.ids, j.stuckIDs.at = ids, time.Now()
	return ids, nil
}
