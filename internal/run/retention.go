package run

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/tenant"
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
		w.e.log.Info("old journal records deleted", "rows", deleted, "retention_days", w.e.retentionDays,
			"body_retention_days", w.e.bodyRetentionDays, "done", done)
	}
	if err != nil {
		return err
	}
	if !done {
		return river.JobSnooze(time.Minute)
	}
	return nil
}

// retainStep is one kind of what retention deletes: a batch deletes some in one transaction and says
// whether more is left.
type retainStep struct {
	days  int // 0 – the step does not run
	batch func(ctx context.Context, cutoff time.Time) (n int64, more bool, err error)
}

// Retain deletes, step by step, what is older than its retention: bodies of steps of every run older
// than BodyRetentionDays (their step rows stay), instructions unused for that long plus a day, then
// finished runs without an object and a conversation that finished more than RetentionDays ago, with
// everything that points at them, and journal events older than RetentionDays of any run, a live run
// of an object too. Bodies go first: their age is a promise of privacy, and a long tail
// of runs must not spend the budget before them. Each batch is one transaction; the time budget is
// checked after each, and what is left waits for the next job (done is false). Runs being worked on
// are skipped, not waited for.
func (e *Engine) Retain(ctx context.Context) (deleted int64, done bool, err error) {
	ctx = tenant.System(ctx, tenant.Cleanup) // old records of every organization
	stop := time.Now().Add(e.retainBudget)
	for _, s := range []retainStep{
		{days: e.webhookEventDays(), batch: e.retainWebhookEvents},
		{days: e.webhookEventDays(), batch: e.retainTrials},
		{days: 1, batch: e.retainActs},
		{days: 1, batch: e.retainCores},
		{days: e.bodyRetentionDays, batch: e.retainBodies},
		{days: e.bodyRetentionDays, batch: e.retainInstructions},
		{days: e.retentionDays, batch: e.retainRuns},
		{days: e.retentionDays, batch: e.retainEvents},
	} {
		if s.days <= 0 {
			continue
		}
		cutoff := e.now().AddDate(0, 0, -s.days)
		for {
			n, more, err := s.batch(ctx, cutoff)
			deleted += n
			if err != nil {
				return deleted, false, err
			}
			if !more {
				break
			}
			if !time.Now().Before(stop) {
				return deleted, false, nil
			}
		}
	}
	return deleted, true, nil
}

// retainBodiesBatch is how many bodies of steps one batch deletes.
const retainBodiesBatch = 5000

// retainBodies deletes a batch of bodies of steps older than the cutoff, of any run; the step rows
// keep has_body, so people see the body expired.
func (e *Engine) retainBodies(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM run_step_bodies WHERE (run_id, seq) IN (
			SELECT run_id, seq FROM run_step_bodies WHERE created_at < $1 ORDER BY created_at LIMIT $2
			FOR UPDATE SKIP LOCKED)`, cutoff, retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

// retainInstructions deletes a batch of instructions older than the cutoff and a day: those in use get
// younger once a day, so age alone tells the unused ones.
func (e *Engine) retainInstructions(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM run_instructions WHERE hash IN (
			SELECT hash FROM run_instructions WHERE created_at < $1 ORDER BY created_at LIMIT $2
			FOR UPDATE SKIP LOCKED)`, cutoff.AddDate(0, 0, -1), retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

// retainEvents deletes a batch of journal events older than the cutoff, whatever run they are of: a
// run of an object lives for ever, its events do not.
func (e *Engine) retainEvents(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM journal_events WHERE id IN (
			SELECT id FROM journal_events WHERE at < $1 ORDER BY at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

// retainStepsBatch bounds the steps one batch of runs deletes: a run of 10 000 steps does not turn a
// batch into millions of rows.
const retainStepsBatch = 50000

// retainRuns deletes up to one batch of runs: at most 500, and no more than 50 000 steps between
// them, but always one. A run an object field still points at stays: its reference has no cascade.
// With ClickHouse a run whose record is not shipped yet stays too.
func (e *Engine) retainRuns(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		WITH picked AS (
			SELECT r.id, r.finished_at, coalesce(r.steps, 0) AS steps FROM runs r
			WHERE r.state = 'done' AND r.object_id IS NULL AND r.finished_at < $1
			  AND NOT EXISTS (SELECT 1 FROM conversation_messages m WHERE m.run_id = r.id)
			  AND NOT EXISTS (SELECT 1 FROM object_fields f WHERE f.run_id = r.id)
			  AND NOT EXISTS (SELECT 1 FROM waits w WHERE w.run_id = r.id AND w.resolved_at IS NULL)
			  AND (NOT $2 OR NOT EXISTS (SELECT 1 FROM journal_outbox j WHERE j.run_id = r.id AND j.shipped_at IS NULL))
			ORDER BY r.finished_at LIMIT $3
			FOR UPDATE OF r SKIP LOCKED),
		counted AS (
			SELECT id, sum(steps) OVER (ORDER BY finished_at, id) AS total,
			       row_number() OVER (ORDER BY finished_at, id) AS n, count(*) OVER () AS picked
			FROM picked)
		SELECT id, picked FROM counted WHERE total <= $4 OR n = 1 ORDER BY n`,
		cutoff, e.drv.Journal != nil, retentionBatch, retainStepsBatch)
	if err != nil {
		return 0, false, err
	}
	var ids []uuid.UUID
	var picked int64
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id, &picked); err != nil {
			rows.Close()
			return 0, false, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, false, err
	}
	// what points at a run goes first: none of these references cascades
	for _, table := range []string{"waits", "drafts", "journal_events", "run_ratings", "run_outcomes", "run_step_bodies", "run_steps", "deliveries", "idempotency", "artifacts", "journal_outbox", "tool_calls_started", "run_sources", "run_messages", "trials", "runs"} {
		col := "run_id"
		if table == "runs" {
			col = "id"
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+col+` = ANY($1)`, ids); err != nil {
			return 0, false, err
		}
	}
	more := picked == retentionBatch || int64(len(ids)) < picked
	return int64(len(ids)), more, tx.Commit(ctx)
}

// webhookEventDays is how long events of webhooks are kept: two weeks, or less when the installation
// keeps bodies for less. It never is without an end: a body holds what other systems send.
func (e *Engine) webhookEventDays() int {
	if e.bodyRetentionDays > 0 {
		return min(webhookKeepDays, e.bodyRetentionDays)
	}
	return webhookKeepDays
}

func (e *Engine) retainWebhookEvents(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM webhook_events WHERE id IN (
			SELECT id FROM webhook_events WHERE at < $1 ORDER BY at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

// retainTrials deletes trials as old as the events they go on: an input is what a system or a person sent.
func (e *Engine) retainTrials(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM trials WHERE id IN (
			SELECT id FROM trials WHERE least(created_at, coalesce(input_at, created_at)) < $1 ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

func (e *Engine) retainActs(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	tag, err := e.pool.Exec(ctx, `
		DELETE FROM agent_acts WHERE (org_id, agent, object_key) IN (
			SELECT org_id, agent, object_key FROM agent_acts WHERE at < $1 ORDER BY at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, retainBodiesBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == retainBodiesBatch, nil
}

// retainCores forgets the cores not seen for a day and who answered the refused messages of a chat by then.
func (e *Engine) retainCores(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	cores, err := e.pool.Exec(ctx, `DELETE FROM core_replicas WHERE seen_at < $1`, cutoff)
	if err != nil {
		return 0, false, err
	}
	told, err := e.pool.Exec(ctx, `DELETE FROM chat_refusals WHERE at < $1`, cutoff)
	return cores.RowsAffected() + told.RowsAffected(), false, err
}
