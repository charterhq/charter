package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/tools"
)

// eventCancelled is the journal event of a run stopped by the platform: cancelData.
const eventCancelled = "run.cancelled"

// Errors of Cancel.
var (
	// ErrRunNotFound means there is no run with the id.
	ErrRunNotFound = errors.New("run not found")
	// ErrRunFinished means the run is done: there is nothing to stop.
	ErrRunFinished = errors.New("run is finished")
	// ErrRunActing means the run already acts, answers or records: an action cut midway would leave
	// an unknown outcome in another system, and the result is accepted anyway.
	ErrRunActing = errors.New("run already executes its action")
)

// CancelResult is a stop of a run; Already says the run was stopped before and the fields are that stop's.
type CancelResult struct {
	RunID    string `json:"run_id"`
	Status   string `json:"status"`
	StateWas string `json:"state_was"`
	By       string `json:"by"`
	Reason   string `json:"reason"`
	Already  bool   `json:"already"`
	// Stopping: a change is on its way and ends, the ones after it are not made.
	Stopping bool `json:"stopping,omitempty"`
	// FinishedStatus is the status of a finished run when Cancel returns ErrRunFinished.
	FinishedStatus string `json:"-"`
	// State is the state of a run that acts when Cancel returns ErrRunActing.
	State string `json:"-"`
}

type cancelData struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
	State  string `json:"state"`
}

// cancellable are the states before the action: a stop there leaves nothing done outside.
var cancellable = map[State]bool{Accepted: true, Filtering: true, Preparing: true, Modeling: true,
	Validating: true, Checking: true, Approving: true}

// cancelTries is how many times a stop looks at a run that moves under it. A lost try is mostly a stage the
// run has passed, so it is well above the stages before the action, with room for deadlocks and for a
// model asked again: the stop then catches the run or finds it acting.
const cancelTries = 30

// Cancel stops a run before its action: the step that runs is cut, a wait is closed, the run records
// as cancelled with who stopped it and why, and its idempotency key is released so the same input can
// run again. A second stop returns the first one with Already.
func (e *Engine) Cancel(ctx context.Context, id uuid.UUID, by, reason string) (CancelResult, error) {
	return e.CancelAs(ctx, id, audit.System(by), reason)
}

// CancelAs is Cancel with the account of who stops the run, for the audit.
func (e *Engine) CancelAs(ctx context.Context, id uuid.UUID, who audit.Actor, reason string) (CancelResult, error) {
	for range cancelTries {
		res, err := e.cancelOnce(ctx, id, who, reason)
		var pe *pgconn.PgError
		if errors.Is(err, errStale) || errors.As(err, &pe) && (pe.Code == "40P01" || pe.ConstraintName == "run_steps_one_running_idx") {
			continue // the run moved, or its worker opened a stage or held the same rows meanwhile: look again
		}
		return res, err
	}
	return CancelResult{}, fmt.Errorf("cancel run %s: %w", id, errStale)
}

func (e *Engine) cancelOnce(ctx context.Context, id uuid.UUID, who audit.Actor, reason string) (CancelResult, error) {
	by := who.Name
	res := CancelResult{RunID: id.String(), Status: StatusCancelled}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// a stop already made answers first: the run is recording or done by now
	var prev []byte
	err = tx.QueryRow(ctx, `SELECT data FROM journal_events WHERE run_id = $1 AND kind = $2 ORDER BY id LIMIT 1`,
		id, eventCancelled).Scan(&prev)
	if err == nil {
		var d cancelData
		if err := json.Unmarshal(prev, &d); err != nil {
			return res, err
		}
		res.By, res.Reason, res.StateWas, res.Already = d.By, d.Reason, d.State, true
		return res, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return res, err
	}

	var state State
	var status, agent, scenario, idem string
	err = tx.QueryRow(ctx, `SELECT state, status, agent, scenario, idempotency_key FROM runs WHERE id = $1`, id).
		Scan(&state, &status, &agent, &scenario, &idem)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrRunNotFound
	}
	if err != nil {
		return res, err
	}
	switch {
	case state == Done:
		res.FinishedStatus = status
		return res, ErrRunFinished
	case state == Executing:
		if ok, err := e.stopBetween(ctx, tx, id, cancelled{state: state, agent: agent, scenario: scenario, idem: idem}, who, reason); err != nil {
			return res, err
		} else if ok {
			res.By, res.Reason, res.StateWas, res.Stopping = by, reason, string(state), true
			return res, tx.Commit(ctx)
		}
		res.State = string(state)
		return res, ErrRunActing
	case state == Modeling:
		// a change the model makes itself ends, and the model gets no further; looked at under the lock its mark takes
		if ok, err := e.stopChange(ctx, tx, id, cancelled{state: state, agent: agent, scenario: scenario, idem: idem}, who, reason); err != nil {
			return res, err
		} else if ok {
			res.By, res.Reason, res.StateWas, res.Stopping = by, reason, string(state), true
			return res, tx.Commit(ctx)
		}
	case !cancellable[state]:
		res.State = string(state)
		return res, ErrRunActing
	}
	res.By, res.Reason, res.StateWas = by, reason, string(state)
	if err := e.cancelRun(ctx, tx, id, cancelled{state: state, agent: agent, scenario: scenario, idem: idem}, who, reason); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

// changeLeft says of run $1 whether a change of it may have left: a step of the list, or a call the model made with a key
// of the installation. The outcome that is not known counts, a call that was never sent does not.
const changeLeft = `(EXISTS (SELECT 1 FROM drafts WHERE run_id = $1 AND called_at IS NOT NULL)
	OR EXISTS (SELECT 1 FROM tool_calls_started WHERE run_id = $1 AND outcome IS DISTINCT FROM '` + tools.OutcomeNotSent + `'))`

// cancelled is what a stop knows of the run it stops.
type cancelled struct {
	state                 State
	agent, scenario, idem string
}

// cancelRun stops, in tx, a run that is in a state before its action.
func (e *Engine) cancelRun(ctx context.Context, tx pgx.Tx, id uuid.UUID, r cancelled, who audit.Actor, reason string) error {
	by := who.Name
	// locks in the order of resolve and transition: waits, river_job, run_steps, runs
	var waitID string
	err := tx.QueryRow(ctx, `SELECT id::text FROM waits WHERE run_id = $1 AND state = 'open' FOR UPDATE`, id).Scan(&waitID)
	switch {
	case err == nil:
		if err := closeWait(ctx, tx, waitID, by); err != nil {
			return err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT id FROM river_job WHERE kind = 'charter_run_step' AND args @> jsonb_build_object('run_id', $1::text)
		AND state IN ('available', 'scheduled', 'retryable', 'running')`, id.String())
	if err != nil {
		return err
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, j := range jobs {
		// a queued job is gone at once; a running one gets its context cancelled
		if _, err := e.client.JobCancelTx(ctx, tx, j); err != nil {
			return fmt.Errorf("cancel step job %d: %w", j, err)
		}
	}
	// the transition enqueues the job that records the run
	if err := e.transition(ctx, tx, id, r.state, Recording, StatusCancelled,
		fmt.Sprintf("cancelled by %s: %s", by, reason), e.now(), 1); err != nil {
		return err
	}
	// nothing was done outside: the same input may run again, delivered anew too. After a change it may not, it would
	// make the change twice
	var changed bool
	if err := tx.QueryRow(ctx, `SELECT `+changeLeft, id).Scan(&changed); err != nil {
		return err
	}
	if r.idem != "" && !changed {
		if _, err := tx.Exec(ctx, `DELETE FROM idempotency WHERE key = $1 AND run_id = $2`, r.idem, id); err != nil {
			return err
		}
	}
	if !changed {
		if _, err := tx.Exec(ctx, `DELETE FROM deliveries WHERE run_id = $1`, id); err != nil {
			return err
		}
	}
	if r.state == Modeling {
		// the cut call may not get to write its usage before the run records
		if _, err := tx.Exec(ctx, `UPDATE runs SET cost_unknown = true WHERE id = $1`, id); err != nil {
			return err
		}
	}
	if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventCancelled, RunID: &id, Agent: r.agent, Scenario: r.scenario,
		Data: cancelData{By: by, Reason: reason, State: string(r.state)}}); err != nil {
		return err
	}
	if err := writeAudit(ctx, tx, who, audit.RunCancel, id.String(), map[string]string{"reason": reason, "state": string(r.state)}); err != nil {
		return err
	}
	return nil
}

// stopBetween stops a run that makes several changes between two of them: the one on its way ends, no other begins. A
// change is marked in a transaction that holds the row of the step and looks for the stop (stoppedNow), so the stop
// comes before the mark or after it. false – the run makes a single change.
func (e *Engine) stopBetween(ctx context.Context, tx pgx.Tx, id uuid.UUID, r cancelled, who audit.Actor, reason string) (bool, error) {
	var seq int64
	err := tx.QueryRow(ctx, `SELECT s.seq FROM run_steps s WHERE s.run_id = $1 AND s.kind = 'stage' AND s.state = $2 AND s.status = 'running'
		AND EXISTS (SELECT 1 FROM drafts d WHERE d.run_id = s.run_id AND d.step IS NOT NULL) FOR UPDATE OF s`, id, string(Executing)).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		var listed, executing bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM drafts WHERE run_id = $1 AND step IS NOT NULL), (SELECT state = $2 FROM runs WHERE id = $1)`,
			id, string(Executing)).Scan(&listed, &executing); err != nil {
			return false, err
		}
		if listed || !executing {
			return false, errStale // between two rows: look again
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, e.sayStopped(ctx, tx, id, r, who, reason)
}

// sayStopped writes that a person stopped a run whose change ends first.
func (e *Engine) sayStopped(ctx context.Context, tx pgx.Tx, id uuid.UUID, r cancelled, who audit.Actor, reason string) error {
	if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventCancelled, RunID: &id, Agent: r.agent, Scenario: r.scenario,
		Data: cancelData{By: who.Name, Reason: reason, State: string(r.state)}}); err != nil {
		return err
	}
	return writeAudit(ctx, tx, who, audit.RunCancel, id.String(), map[string]string{"reason": reason, "state": string(r.state)})
}

// stopChange stops a run whose model has a change on its way; false – it has none.
func (e *Engine) stopChange(ctx context.Context, tx pgx.Tx, id uuid.UUID, r cancelled, who audit.Actor, reason string) (bool, error) {
	var seq int64
	err := tx.QueryRow(ctx, `SELECT seq FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = $2 AND status = 'running' FOR UPDATE`, id, string(Modeling)).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // between two attempts: nothing is on its way
	}
	if err != nil {
		return false, err
	}
	var going bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM drafts WHERE run_id = $1 AND step LIKE '`+loopStep+`%' AND called_at IS NOT NULL AND state = 'planned')`, id).Scan(&going); err != nil || !going {
		return false, err
	}
	return true, e.sayStopped(ctx, tx, id, r, who, reason)
}

// stoppedNow says whether a person has stopped the run, in a transaction that holds the row of its step (own).
func stoppedNow(ctx context.Context, q Querier, id uuid.UUID) (yes bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM journal_events WHERE run_id = $1 AND kind = $2)`, id, eventCancelled).Scan(&yes)
	return yes, err
}

// errRunStopped: a person stopped the run before its next change.
var errRunStopped = errors.New("the run was stopped")

// stillGoing is errRunStopped for a step of a list whose run was stopped; a single action is not stopped once it begins.
func stillGoing(ctx context.Context, tx pgx.Tx, r runRow) error {
	if r.Draft == uuid.Nil {
		return nil
	}
	if stopped, err := stoppedNow(ctx, tx, r.ID); err != nil {
		return err
	} else if stopped {
		return errRunStopped
	}
	return nil
}

// closeWait closes an open wait in tx without moving its run.
func closeWait(ctx context.Context, tx pgx.Tx, waitID, by string) error {
	_, err := tx.Exec(ctx, `UPDATE waits SET state = 'cancelled', resolved_by = $2, resolved_at = now() WHERE id = $1`,
		waitID, by)
	return err
}

// escapeMentions keeps text people wrote from notifying a whole channel when it is posted.
func escapeMentions(s string) string { return strings.ReplaceAll(s, "@", "@​") }
