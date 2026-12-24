package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
)

// takeBatch bounds the jobs one pass takes over; the next pass takes the rest.
const takeBatch = 100

// lostJob is a job of the queue a lost core has begun.
type lostJob struct {
	ID           int64
	Kind         string
	Args         json.RawMessage
	Attempt, Max int
	Core         string
}

// rawArgs are the arguments of a job as the queue keeps them.
type rawArgs struct {
	kind string
	args json.RawMessage
}

func (a rawArgs) Kind() string                 { return a.kind }
func (a rawArgs) MarshalJSON() ([]byte, error) { return a.args, nil }

// TakeOver gives the work of lost cores to whoever has a free place, me among them, and says how much. Lost are the
// cores that let go of a step (replica.Core.Lost). A step of a run, an event and a deadline go on; any other job
// comes again by itself and is only finished. pool is not the one the steps use: they may hold it whole.
func (e *Engine) TakeOver(ctx context.Context, pool *pgxpool.Pool, me string, lost []string) (int, error) {
	if len(lost) == 0 {
		return 0, nil
	}
	rows, err := pool.Query(tenant.System(ctx, tenant.Work), `
		SELECT id, kind, args, attempt, max_attempts, attempted_by[cardinality(attempted_by)] FROM river_job
		WHERE state = 'running' AND attempted_by[cardinality(attempted_by)] = ANY($1) ORDER BY id LIMIT $2`, lost, takeBatch)
	if err != nil {
		return 0, err
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lostJob])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, j := range jobs {
		took, err := e.takeJob(ctx, pool, me, "lost", j)
		if err != nil {
			if ctx.Err() != nil {
				return n, err
			}
			// one that cannot be taken now, locked by a session that is not dead yet, does not hold up the others
			e.log.Warn("the job of a lost core not taken over", "job", j.ID, "kind", j.Kind, "core", j.Core, "err", err)
			continue
		}
		if took {
			n++
		}
	}
	e.metrics.TakenOver(n)
	return n, nil
}

// TakeOrphans puts back into the queue the jobs it counts as of this core and nobody does: the answer to a fetch or
// the word of an end got lost with a connection. Call it at intervals; a job counts after two looks.
func (e *Engine) TakeOrphans(ctx context.Context, pool *pgxpool.Pool, me string) (int, error) {
	rows, err := pool.Query(tenant.System(ctx, tenant.Work), `
		SELECT id, kind, args, attempt, max_attempts, attempted_by[cardinality(attempted_by)] FROM river_job
		WHERE state = 'running' AND attempted_by[cardinality(attempted_by)] = $1 ORDER BY id`, me)
	if err != nil {
		return 0, err
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lostJob])
	if err != nil {
		return 0, err
	}
	held := map[int64]lostJob{}
	ids := make([]int64, len(jobs))
	for i, j := range jobs {
		held[j.ID], ids[i] = j, j.ID
	}
	n := 0
	for _, id := range e.begun.orphans(ids) {
		took, err := e.takeJob(ctx, pool, me, "orphan", held[id])
		if err != nil {
			return n, err
		}
		if took {
			n++
		}
	}
	e.metrics.TakenOver(n)
	return n, nil
}

// takeJob ends a job of a lost core and puts another with the same arguments and the attempts already spent into
// the queue. The job itself does not go back: the lost core, awake again, would finish the work of the other one.
func (e *Engine) takeJob(ctx context.Context, pool *pgxpool.Pool, me, why string, j lostJob) (bool, error) {
	var in struct {
		RunID uuid.UUID `json:"run_id"`
		Org   uuid.UUID `json:"org"`
	}
	if err := json.Unmarshal(j.Args, &in); err != nil {
		return false, err
	}
	ctx = tenant.With(ctx, tenant.JobOrg(in.Org))
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE river_job SET state = 'discarded', finalized_at = now(),
		       errors = array_append(errors, jsonb_build_object('at', now(), 'attempt', attempt, 'error', $4::text, 'trace', ''))
		WHERE id = (SELECT id FROM river_job WHERE id = $1 AND state = 'running' AND attempt = $2
		            AND attempted_by[cardinality(attempted_by)] = $3 FOR UPDATE SKIP LOCKED)`, j.ID, j.Attempt, j.Core, map[string]string{"lost": "the core was lost", "orphan": "the core lost the job"}[why])
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	again := false
	switch j.Kind {
	case stepArgs{}.Kind():
		if again, err = e.takeStep(ctx, tx, me, why, j, in.RunID); err != nil {
			return false, err
		}
	case webhookArgs{}.Kind(), deadlineArgs{}.Kind():
		if again = j.Attempt < j.Max; !again {
			e.log.Error("a job took the core with it every time", "job", j.ID, "kind", j.Kind, "attempts", j.Attempt)
		}
	}
	if again {
		res, err := e.client.InsertTx(ctx, tx, rawArgs{j.Kind, j.Args}, nil)
		if err != nil {
			return false, err
		}
		// the time of the old job puts the new one first in the queue
		if _, err := tx.Exec(ctx, `UPDATE river_job n SET attempt = o.attempt, max_attempts = o.max_attempts, errors = o.errors, scheduled_at = o.scheduled_at
			FROM river_job o WHERE n.id = $2 AND o.id = $1`, j.ID, res.Job.ID); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// takeStep closes the stage a lost core left open; again says the step is done once more.
func (e *Engine) takeStep(ctx context.Context, tx pgx.Tx, me, why string, j lostJob, id uuid.UUID) (again bool, err error) {
	// the order of an answer of people: its wait, then the rows of the journal. A transition on its way ends before,
	// and then there is a later job
	if _, err := tx.Exec(ctx, `SELECT 1 FROM waits WHERE run_id = $1 AND state = 'open' FOR UPDATE`, id); err != nil {
		return false, err
	}
	var stage *int64
	rows, err := tx.Query(ctx, `SELECT seq, kind = 'stage' FROM run_steps WHERE run_id = $1 AND status = 'running' ORDER BY seq FOR UPDATE`, id)
	if err != nil {
		return false, err
	}
	var seq int64
	var isStage bool
	if _, err := pgx.ForEachRow(rows, []any{&seq, &isStage}, func() error {
		if isStage {
			s := seq
			stage = &s
		}
		return nil
	}); err != nil {
		return false, err
	}
	var state State
	var agent, scenario string
	var asked bool
	err = tx.QueryRow(ctx, `
		SELECT r.state, r.agent, r.scenario,
		       EXISTS (SELECT 1 FROM waits w WHERE w.run_id = r.id AND w.state = 'open' AND w.asked_at IS NOT NULL)
		FROM runs r WHERE r.id = $1`, id).Scan(&state, &agent, &scenario, &asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	later, err := laterJob(ctx, tx, id, j.ID)
	if err != nil {
		return false, err
	}
	// the core was lost after its step was done and before the queue heard of it: the run goes on already, is
	// over, or waits for people who were asked
	if later || state == Done || state == Approving && asked {
		return false, nil
	}
	if err := e.payLost(ctx, tx, id, stage, agent); err != nil {
		return false, err
	}
	if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventHandedOver, RunID: &id, StepSeq: stage, Agent: agent, Scenario: scenario,
		Data: map[string]string{"reason": why, "state": string(state), "from": j.Core, "to": me}}); err != nil {
		return false, err
	}
	if j.Attempt >= j.Max {
		return false, e.failLost(ctx, tx, j, id, state)
	}
	_, err = tx.Exec(ctx, `UPDATE run_steps SET status = 'interrupted', finished_at = now(), updated_at = now() WHERE run_id = $1 AND status = 'running'`, id)
	return true, err
}

// laterJob says the run has a step after the one of job: that one ended, whatever the queue says of it.
func laterJob(ctx context.Context, q Querier, run uuid.UUID, job int64) (later bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM river_job WHERE kind = 'charter_run_step' AND id > $2 AND args @> jsonb_build_object('run_id', $1::uuid::text))`,
		run, job).Scan(&later)
	return later, err
}

// payLost counts what the attempt of a lost core asked for: the tokens of the calls that ended are in the run
// already, its counts and the window of tokens are not. As after a handover they do not count in the limits of
// the run. What a call still open cost nobody knows.
func (e *Engine) payLost(ctx context.Context, tx pgx.Tx, id uuid.UUID, stage *int64, agent string) error {
	if stage == nil {
		return nil
	}
	var tokens int64
	if err := tx.QueryRow(ctx, `
		WITH c AS (
			SELECT count(*) FILTER (WHERE kind = 'model_call') AS m, count(*) FILTER (WHERE kind = 'tool_call') AS t,
			       coalesce(bool_or(kind = 'model_call' AND status = 'running'), false) AS open,
			       coalesce(sum(tokens_in + tokens_out) FILTER (WHERE kind = 'model_call'), 0) AS tokens
			FROM run_steps WHERE run_id = $1 AND parent_seq = $2)
		UPDATE runs SET model_calls = model_calls + c.m, handed_model_calls = handed_model_calls + c.m,
		       tool_calls = tool_calls + c.t, handed_tool_calls = handed_tool_calls + c.t, cost_unknown = cost_unknown OR c.open
		FROM c WHERE id = $1 RETURNING c.tokens`, id, *stage).Scan(&tokens); err != nil {
		return err
	}
	if tokens == 0 || !e.points.Checks() {
		return nil
	}
	s, err := agentSubject(ctx, tx, agent)
	if err != nil {
		return err
	}
	return e.points.Record(ctx, tx, entitlement.ModelsTokens, s, tokens)
}

// failLost ends a run whose step took a core with it every time: failed, and in the journal like any other. A run
// that was being recorded is over at once.
func (e *Engine) failLost(ctx context.Context, tx pgx.Tx, j lostJob, id uuid.UUID, state State) error {
	why := fmt.Sprintf("%s: the core that did the step was lost, %d attempts", state, j.Attempt)
	if state == Approving {
		if err := closeFailedWait(ctx, tx, id); err != nil {
			return err
		}
	}
	if state != Recording {
		return e.transition(ctx, tx, id, state, Recording, StatusFailed, why, e.now(), j.Attempt)
	}
	r, err := e.load(ctx, id)
	if err != nil {
		return err
	}
	// the record is of what this transaction has written, which load does not see
	r.Error = why
	if err := tx.QueryRow(ctx, `SELECT model_calls, tool_calls, cost_unknown FROM runs WHERE id = $1`, id).
		Scan(&r.Usage.ModelCalls, &r.Usage.ToolCalls, &r.Usage.CostUnknown); err != nil {
		return err
	}
	status := r.Status
	if status == "" || status == StatusOK {
		status = StatusFailed
	}
	write, err := e.recorded(ctx, r, status, nil)
	if err != nil {
		return err
	}
	if err := write(ctx, tx); err != nil {
		return err
	}
	return e.transition(ctx, tx, id, Recording, Done, status, why, e.now(), j.Attempt)
}

// CutTaken cuts the steps of this core another one has taken over. A core that was silent calls it when it is awake
// again. It takes no lock: it would wait for the end of a step of its own, and cut it for being over.
func (e *Engine) CutTaken(ctx context.Context, pool *pgxpool.Pool) {
	for seq, s := range e.begun.list() {
		qctx, cancel := context.WithTimeout(tenant.With(ctx, s.org), 5*time.Second)
		taken, err := takenOver(qctx, pool, s.run, seq)
		cancel()
		if err == nil && taken {
			s.cut(errTaken)
		}
	}
}
