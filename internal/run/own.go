package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/outage"
)

// A step has one owner, and the database says who: the open row of its stage. A core that was silent for so long
// that another took its step over (takeover.go) finds the row closed. It asks before everything others would see:
// a write of the run, a call of a tool, a message.

// errTaken ends a step whose stage is closed: another core has it, or people stopped the run.
var errTaken = errors.New("the step is no longer of this core")

// own is errTaken when the stage of r is not open any more. In a transaction it holds the row until the end, so
// nobody takes the step over in between.
func own(ctx context.Context, q Querier, r runRow) error {
	if r.StageSeq == 0 {
		return nil // a run in flight across the upgrade has no open row
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM run_steps WHERE run_id = $1 AND seq = $2 AND status = 'running' FOR SHARE`, r.ID, r.StageSeq).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errTaken
	}
	return err
}

// ownJob is errTaken when the queue gave the job to somebody else since: a job taken over is finished, and one
// the queue rescued has another attempt.
func ownJob(ctx context.Context, q Querier, job *rivertype.JobRow) error {
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM river_job WHERE id = $1 AND state = 'running' AND attempt = $2 AND attempted_by = $3 FOR SHARE`,
		job.ID, job.Attempt, job.AttemptedBy).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errTaken
	}
	return err
}

// ownPort asks before every call of the model loop whether the step is still of this core. When it is not, the
// whole step is cut: the model has nobody to answer to.
type ownPort struct {
	driver.ScopedTools
	e *Engine
	r runRow
}

func (p ownPort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	// while the database is away the call waits: the model, told of it, would answer without what it asked for
	switch err := outage.Patiently(ctx, outage.Patience, finalWriteTimeout, func(ctx context.Context) error { return own(ctx, p.e.pool, p.r) }); {
	case errors.Is(err, errTaken):
		p.e.begun.cut(p.r.StageSeq, errTaken)
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: cannot check the step now, try later", driver.ErrNotSent)
	}
	return p.ScopedTools.Call(ctx, tool, args)
}

// AnswerNow is of the port under it.
func (p ownPort) AnswerNow() bool { return answerNow(p.ScopedTools) }

// takenOver says another core closed the stage of r: a stage that ended has an outcome, also one people stopped.
func takenOver(ctx context.Context, q Querier, id uuid.UUID, stage int64) (bool, error) {
	var taken bool
	err := q.QueryRow(ctx, `SELECT status <> 'running' AND coalesce(outcome, '') = '' FROM run_steps WHERE run_id = $1 AND seq = $2`, id, stage).Scan(&taken)
	return taken, err
}
