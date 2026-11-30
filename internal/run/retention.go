package run

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const (
	retentionBatch    = 500
	defaultRetainTime = 4 * time.Minute
	retentionInterval = 6 * time.Hour
)

type retentionArgs struct{}

func (retentionArgs) Kind() string { return "charter_retention" }

// one retention job at a time, however often the core restarts
func (retentionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}}
}

type retentionWorker struct {
	river.WorkerDefaults[retentionArgs]
	e *Engine
}

// Work deletes old runs within its time budget; what is left waits a minute and goes on, so the job
// never holds a worker for long.
func (w *retentionWorker) Work(ctx context.Context, _ *river.Job[retentionArgs]) error {
	deleted, done, err := w.e.Retain(ctx)
	if deleted > 0 {
		w.e.log.Info("old runs deleted", "runs", deleted, "retention_days", w.e.retentionDays, "done", done)
	}
	if err != nil {
		return err
	}
	if !done {
		return river.JobSnooze(time.Minute)
	}
	return nil
}

// Retain deletes finished runs without an object and a conversation that finished more than
// RetentionDays ago, with everything that points at them, in batches of one transaction each. It
// stops when nothing is left (done) or its time budget is spent. Runs being worked on are skipped,
// not waited for.
func (e *Engine) Retain(ctx context.Context) (deleted int64, done bool, err error) {
	if e.retentionDays <= 0 {
		return 0, true, nil
	}
	stop := time.Now().Add(e.retainBudget)
	cutoff := e.now().AddDate(0, 0, -e.retentionDays)
	for {
		n, err := e.retainBatch(ctx, cutoff)
		deleted += n
		if err != nil || n < retentionBatch {
			return deleted, err == nil, err
		}
		if !time.Now().Before(stop) {
			return deleted, false, nil
		}
	}
}

// retainBatch deletes up to one batch of runs. A run an object field still points at stays: its
// reference has no cascade. With ClickHouse a run whose record is not shipped yet stays too.
func (e *Engine) retainBatch(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		SELECT r.id FROM runs r
		WHERE r.state = 'done' AND r.object_id IS NULL AND r.finished_at < $1
		  AND NOT EXISTS (SELECT 1 FROM conversation_messages m WHERE m.run_id = r.id)
		  AND NOT EXISTS (SELECT 1 FROM object_fields f WHERE f.run_id = r.id)
		  AND NOT EXISTS (SELECT 1 FROM waits w WHERE w.run_id = r.id AND w.resolved_at IS NULL)
		  AND (NOT $2 OR NOT EXISTS (SELECT 1 FROM journal_outbox j WHERE j.run_id = r.id AND j.shipped_at IS NULL))
		ORDER BY r.finished_at LIMIT $3
		FOR UPDATE OF r SKIP LOCKED`, cutoff, e.drv.Journal != nil, retentionBatch)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	// what points at a run goes first: none of these references cascades
	for _, table := range []string{"waits", "drafts", "run_steps", "deliveries", "idempotency", "artifacts", "journal_outbox", "runs"} {
		col := "run_id"
		if table == "runs" {
			col = "id"
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+col+` = ANY($1)`, ids); err != nil {
			return 0, err
		}
	}
	return int64(len(ids)), tx.Commit(ctx)
}
