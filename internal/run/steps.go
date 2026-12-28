package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/render"
	"github.com/charterhq/charter/internal/schema"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

const (
	stepMaxAttempts = 5
	// timeoutPrefix marks a model timeout in the errors River keeps of a job: the second one in the
	// same stage fails the run instead of a repeat, which would most likely time out again.
	timeoutPrefix          = "timeout: "
	defaultApprovalTimeout = 24 * time.Hour
	validationPrefix       = "validation: "
)

// stepArgs is the next step of a run. Org is the organization of the run: the job reads the run in it,
// and a run of another organization is not found (a job queued before 022 has none: the default).
type stepArgs struct {
	RunID string    `json:"run_id"`
	Org   uuid.UUID `json:"org"`
}

func (stepArgs) Kind() string { return "charter_run_step" }

func (stepArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: stepMaxAttempts} }

type deadlineArgs struct {
	WaitID string    `json:"wait_id"`
	Org    uuid.UUID `json:"org"`
}

func (deadlineArgs) Kind() string { return "charter_wait_deadline" }

type shipArgs struct{}

func (shipArgs) Kind() string { return "charter_journal_ship" }

// runRow is a run with its scenario, as a step sees it.
type runRow struct {
	// Step is the step the run is narrowed to (only), Later the values its arguments lack yet.
	Step  *ActionStep
	Later []driver.LaterValue
	// TakesKeys: people are asked for keys in conversations with the agent (keys.go).
	TakesKeys bool
	ID        uuid.UUID
	Agent     string
	// Org, Owner and OwnerAdmin are the subject the actions of the run act as (spec 021)
	Org, Owner uuid.UUID
	OwnerAdmin bool
	Version    string
	Scenario   string
	Connection string
	State      State
	Status     string
	Env        Envelope
	ObjectKey  string
	IdemKey    string
	Input      json.RawMessage
	Output     json.RawMessage
	Usage      driver.Usage
	Error      string
	ReceivedAt time.Time
	StartedAt  *time.Time
	Scn        Scenario
	// Systems are the systems the package of the version describes itself.
	Systems    integration.OwnSystems
	Identities map[string]string
	// Params and Docs are what the run knows beyond its input: the scenario parameters for its
	// connection and the knowledge files of the agent and the connection.
	Params map[string]any
	Docs   []Doc
	// StageSeq, StageAttempt and StageEntry are the open row of the stage in run_steps; zero without one.
	// StageAttempt counts in the journal; StageJob is the attempt of the queue that opened the row and JobAttempt
	// the one of now: a step handed over keeps its number in the queue.
	StageSeq             int64
	StageAttempt         int
	StageJob, JobAttempt int
	StageEntry           int
	// HandedModel and HandedTools are the calls of attempts handed over: they do not count in the limits of the run.
	HandedModel, HandedTools int
	// SubSteps is how many steps under the stages the run has recorded: its limit is 10 000.
	SubSteps int
	// BodyBytes is the size of the bodies of steps the run has kept: its limit is MaxRunBodies.
	// BodiesFull says an earlier stage hit that limit and warned: nothing more is kept.
	BodyBytes  int64
	BodiesFull bool
	// OutcomeSaid is the result the model named in its last attempt; nil when it named none.
	OutcomeSaid *string
	// Said is what the model answered in the other fields of the core in its last attempt.
	Said said
	// End is how the plan of the run ended, known at its record; nil – it had none.
	End *listEnd
	// Stopped says the platform stopped the run (event run.cancelled): who and why. A cancelled status
	// without it is a rejected, expired or superseded approval, which tells nobody.
	Stopped                  bool
	StoppedBy, StoppedReason string
	// UnknownCalls are the functions of calls whose outcome is unknown, for the notice of a stop.
	UnknownCalls string
	// Draft is the row of the step the run is narrowed to (only); uuid.Nil – the run as it is.
	Draft uuid.UUID
}

func (e *Engine) load(ctx context.Context, id uuid.UUID) (runRow, error) {
	var r runRow
	var env, scn, ids, conn, own []byte
	var maxTokens int
	// the subject of the run's actions is read only when the points ask or events go out: the open
	// build without subscribers spends no join on a step
	subject, subjectJoin := `r.org_id, '00000000-0000-0000-0000-000000000000'::uuid, false`, ``
	if e.points.Checks() || e.points.Subscribed() {
		subject = `r.org_id, a.owner_id, EXISTS (SELECT 1 FROM organization_members m
			WHERE m.account_id = a.owner_id AND m.org_id = r.org_id AND m.role = 'admin')`
		subjectJoin = `JOIN agents a ON a.name = r.agent AND (a.org_id = r.org_id OR a.visible_to = 'installation')`
	}
	err := e.pool.QueryRow(ctx, `
		SELECT r.id, r.agent, v.version, r.scenario, r.connection, r.state, r.status, r.envelope,
		       r.object_key, r.idempotency_key, r.input, r.output,
		       r.tokens_in, r.tokens_out, r.tokens_cached, r.tokens_reasoning, r.tool_calls, r.tool_errors, r.model_calls, r.cost,
		       r.cost_unknown, r.model, r.provider, r.finish_reason, r.error,
		       r.received_at, r.started_at, v.package -> 'scenarios' -> r.scenario,
		       coalesce(v.package -> 'agent' -> 'spec' -> 'identities', '[]'::jsonb),
		       coalesce(v.package -> 'connections' -> r.connection, 'null'::jsonb), v.package -> 'systems',
		       coalesce((v.package #>> '{agent,spec,budgets,max_tokens_per_run}')::bigint, 0),
		       EXISTS (SELECT 1 FROM jsonb_each(v.package -> 'scenarios') s WHERE s.value -> 'tools' ?| $2),
		       coalesce(st.seq, 0), coalesce(st.attempt, 0), coalesce(st.job_attempt, st.attempt, 0), coalesce(st.entry, 0),
		       r.handed_model_calls, r.handed_tool_calls,
		       (SELECT count(*) FROM run_steps c WHERE c.run_id = r.id AND c.kind <> 'stage'),
		       (SELECT coalesce(sum(octet_length(coalesce(b.input, '')) + octet_length(coalesce(b.output, ''))), 0)
		        FROM run_step_bodies b WHERE b.run_id = r.id),
		       EXISTS (SELECT 1 FROM journal_events j WHERE j.run_id = r.id AND j.kind = 'run.warning'
		               AND j.data ->> 'reason' = 'bodies_limit'),
		       r.outcome_said, r.said,
		       c.data IS NOT NULL, coalesce(c.data ->> 'by', ''), coalesce(c.data ->> 'reason', ''),
		       coalesce((SELECT string_agg(DISTINCT f, ', ') FROM (
		                 SELECT u.data ->> 'function' AS f FROM journal_events u
		                 WHERE u.run_id = r.id AND u.kind = 'tool.outcome_unknown'
		                 UNION -- a writing call still running when the stop came: its cut is not written yet
		                 SELECT t.function FROM tool_calls_started t WHERE t.run_id = r.id AND t.outcome IS NULL) x), ''),
		       `+subject+`
		FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id `+subjectJoin+`
		LEFT JOIN LATERAL (SELECT s.seq, s.attempt, s.job_attempt, s.entry FROM run_steps s
		                   WHERE s.run_id = r.id AND s.kind = 'stage' AND s.status = 'running' LIMIT 1) st ON true
		LEFT JOIN LATERAL (SELECT j.data FROM journal_events j
		                   WHERE j.run_id = r.id AND j.kind = 'run.cancelled' ORDER BY j.id LIMIT 1) c ON true
		WHERE r.id = $1`, id, keyTools).Scan(&r.ID, &r.Agent, &r.Version, &r.Scenario, &r.Connection, &r.State, &r.Status,
		&env, &r.ObjectKey, &r.IdemKey, &r.Input, &r.Output,
		&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CachedTokens, &r.Usage.ReasoningTokens, &r.Usage.ToolCalls,
		&r.Usage.ToolErrors, &r.Usage.ModelCalls, &r.Usage.Cost, &r.Usage.CostUnknown, &r.Usage.Model, &r.Usage.Provider, &r.Usage.FinishReason, &r.Error, &r.ReceivedAt, &r.StartedAt, &scn, &ids, &conn, &own, &maxTokens, &r.TakesKeys,
		&r.StageSeq, &r.StageAttempt, &r.StageJob, &r.StageEntry, &r.HandedModel, &r.HandedTools, &r.SubSteps, &r.BodyBytes, &r.BodiesFull, &r.OutcomeSaid, &r.Said,
		&r.Stopped, &r.StoppedBy, &r.StoppedReason, &r.UnknownCalls, &r.Org, &r.Owner, &r.OwnerAdmin)
	if err != nil {
		return r, err
	}
	var idents []Identity
	if err := json.Unmarshal(ids, &idents); err != nil {
		return r, fmt.Errorf("decode identities: %w", err)
	}
	for _, i := range idents {
		if r.Identities == nil {
			r.Identities = map[string]string{}
		}
		r.Identities[i.System] = i.Account
	}
	if err := json.Unmarshal(env, &r.Env); err != nil {
		return r, fmt.Errorf("decode envelope: %w", err)
	}
	if r.Env.Ungranted {
		for sys := range r.Identities {
			r.Identities[sys] = "" // the system still picks the channel driver, its common bot writes
		}
	}
	if err := json.Unmarshal(scn, &r.Scn); err != nil {
		return r, fmt.Errorf("decode scenario: %w", err)
	}
	if r.Scn.MaxTokens == 0 {
		r.Scn.MaxTokens = maxTokens
	}
	if own != nil {
		if err := json.Unmarshal(own, &r.Systems); err != nil {
			return r, fmt.Errorf("decode systems: %w", err)
		}
	}
	var c *Connection
	if err := json.Unmarshal(conn, &c); err != nil {
		return r, fmt.Errorf("decode connection: %w", err)
	}
	r.Params, r.Docs = runContext(r.Scn, c)
	return r, nil
}

// runContext: the parameters a scenario runs with for a connection and the knowledge it sees,
// the agent's files first, then the team's.
func runContext(s Scenario, c *Connection) (map[string]any, []Doc) {
	params, docs := s.Params, slices.Clone(s.Knowledge)
	if c != nil {
		if p, ok := c.ScenarioParams[s.Name]; ok {
			params = p
		}
		docs = append(docs, c.Knowledge...)
	}
	return params, docs
}

func (r runRow) target() driver.Target {
	if r.Env.Reply != nil {
		return *r.Env.Reply
	}
	return driver.Target{}
}

// quiet says the run writes to no channel, neither its answer nor a question to people: a talk, whose
// people read it there, and an event of a webhook without a place to answer in. The driver of a channel
// may have a default place, so an empty target is not enough.
func (r runRow) quiet() bool { return r.Env.Talk || r.Env.Webhook != "" && r.Env.Reply == nil }

// outcome of a step: where the run goes next and what to write with the transition.
type outcome struct {
	next    State
	status  string
	errText string
	apply   func(ctx context.Context, tx pgx.Tx) error
	stay    bool // the step parked the run itself (approval wait)
	// usage is what a model stage that ends without apply consumed: settled before the transition
	usage *stepError
	// unknown: the action may have been done
	unknown bool
}

type stepWorker struct {
	river.WorkerDefaults[stepArgs]
	e *Engine
}

// Work does a step. Cut because the core stops, wherever it was, it goes back to the queue and costs no attempt: on
// the last one an error would leave the run without a job for ever.
func (w *stepWorker) Work(ctx context.Context, job *river.Job[stepArgs]) error {
	err := w.work(ctx, job)
	var gone *rivertype.JobCancelError
	if err != nil && driver.HandingOver(ctx) && !errors.As(err, &gone) {
		return river.JobSnooze(0)
	}
	return err
}

func (w *stepWorker) work(ctx context.Context, job *river.Job[stepArgs]) error {
	e := w.e
	id, err := uuid.Parse(job.Args.RunID)
	if err != nil {
		return river.JobCancel(err)
	}
	ctx = tenant.With(ctx, tenant.JobOrg(job.Args.Org))
	r, err := e.load(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return river.JobCancel(fmt.Errorf("run %s is not in organization %s", id, tenant.JobOrg(job.Args.Org)))
	}
	if err != nil {
		return err
	}
	if r.State == Done {
		return nil
	}
	r.JobAttempt = job.Attempt
	open, err := e.ownStage(ctx, r, job.JobRow)
	if err == nil && !open {
		err = e.openStage(ctx, &r, job.JobRow)
	}
	if errors.Is(err, errTaken) {
		return nil // another core has the step: the queue has finished this job
	}
	if err != nil {
		return err
	}
	ctx, cut := context.WithCancelCause(ctx)
	defer cut(nil)
	defer e.begun.track(r, cut)()
	if !r.State.acts() { // those that act know where they may be cut
		var done context.CancelFunc
		ctx, done = driver.Finish(ctx, handoverGrace)
		defer done()
	}
	started := e.now()
	sw := e.newStepWriter(r)
	e.pause(r, "begun")
	out, stepErr := e.step(ctx, r, sw)
	e.pause(r, "done")
	dctx, drained := driver.Finish(ctx, stepWriteTimeout)
	sw.drain(dctx) // the ends of the last steps, before anything settles the stage
	drained()
	var snooze *river.JobSnoozeError
	if errors.As(stepErr, &snooze) {
		sw.warnUnflushed()
		return stepErr // waiting its turn is not a failed attempt
	}
	if errors.Is(stepErr, errTaken) {
		e.closeStage(ctx, r, sw, stepErr) // people may have stopped the run: then it still pays for the calls
		return nil
	}
	if stepErr != nil && driver.HandingOver(ctx) {
		e.closeStage(ctx, r, sw, stepErr) // a row left open has begun, so nobody takes it for theirs
		return stepErr
	}
	if stepErr != nil {
		timeout := r.State == Modeling && isTimeout(ctx, stepErr) // the rule of a model timeout, not of a slow channel
		again := timeout && timedOutBefore(job.Errors)
		if (job.Attempt < job.MaxAttempts && !again) || r.State == Recording {
			e.closeStage(ctx, r, sw, stepErr)
			if timeout {
				return fmt.Errorf(timeoutPrefix+"%w", stepErr)
			}
			return stepErr
		}
		// Out of attempts, or a second timeout: the run fails and still reaches the journal.
		text := fmt.Sprintf("%s: %v", r.State, stepErr)
		if timeout {
			text = fmt.Sprintf("%s: model timeout: %v, %d attempts", r.State, stepErr, job.Attempt)
		}
		out = outcome{next: Recording, status: StatusFailed, errText: text}
		var se *stepError
		if errors.As(stepErr, &se) {
			out.usage = se
		}
	}
	if out.stay {
		sw.warnUnflushed()
		return nil
	}
	// the step is done: what it came to is written, also when the time of the core is over at this moment. While the
	// database is away it is kept here: done again, the step would ask the model again, or not know of its change
	ctx = context.WithoutCancel(ctx)
	kept, settled, tries := sw.counts(), false, 0
	err = outage.Patiently(ctx, outage.Patience, finalWriteTimeout, func(ctx context.Context) error {
		sw.setCounts(kept)
		tries++
		var err error
		settled, err = e.settleStep(ctx, r, sw, out, started, job.Attempt)
		return err
	})
	if err == nil && !settled && tries > 1 {
		// an attempt before may have gone through, and only its answer was lost
		if qerr := e.pool.QueryRow(ctx, `SELECT outcome = $3 FROM run_steps WHERE run_id = $1 AND seq = $2`, r.ID, r.StageSeq, string(out.next)).Scan(&settled); qerr != nil {
			settled = false
		}
	}
	if err != nil || !settled {
		return err
	}
	e.countRun(ctx, r, out.next)
	return nil
}

// settleStep writes what a step came to and moves the run on, in one transaction. false – the step is not of this
// core any more, the run was stopped, or an earlier attempt to write it went through and only its answer was lost.
func (e *Engine) settleStep(ctx context.Context, r runRow, sw *stepWriter, out outcome, started time.Time, attempt int) (bool, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if r.State == Approving && out.status == StatusFailed {
		if err := closeFailedWait(ctx, tx, r.ID); err != nil { // before the rows of the journal, as an answer takes them
			return false, err
		}
	}
	if err := own(ctx, tx, r); errors.Is(err, errTaken) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if out.apply != nil {
		if err := out.apply(ctx, tx); err != nil {
			return false, err
		}
	}
	if out.usage != nil {
		if err := e.reconcile(ctx, tx, r, sw, out.usage.usage, out.usage.err); err != nil {
			return false, err
		}
	}
	if err := sw.flush(ctx, tx); err != nil {
		return false, err
	}
	if err := e.transition(ctx, tx, r.ID, r.State, out.next, out.status, out.errText, started, attempt); err != nil {
		if errors.Is(err, errStale) {
			return false, nil
		}
		return false, err
	}
	return true, tx.Commit(ctx)
}

// countRun tells the metrics that run r began or ended with the step that is written now.
func (e *Engine) countRun(ctx context.Context, r runRow, next State) {
	if e.metrics == nil {
		return
	}
	if r.State == Accepted {
		e.metrics.RunStarted()
	}
	if next != Done {
		return
	}
	var status string
	var seconds float64
	if err := e.pool.QueryRow(ctx, `SELECT status, coalesce(extract(epoch FROM finished_at - coalesce(started_at, received_at)) - wait_ms / 1000.0, 0)::float8
		FROM runs WHERE id = $1`, r.ID).Scan(&status, &seconds); err != nil {
		e.log.Warn("metrics: a finished run not counted", "run_id", r.ID, "err", err)
		return
	}
	e.metrics.RunFinished(status, time.Duration(seconds*float64(time.Second)))
	if !r.Scn.listed() && len(r.Scn.Loop) == 0 {
		return
	}
	rows, err := e.pool.Query(ctx, `SELECT state, count(*) FROM drafts WHERE run_id = $1 AND state NOT IN ('planned', 'waiting') GROUP BY state`, r.ID)
	if err == nil {
		var state string
		var n int
		_, err = pgx.ForEachRow(rows, []any{&state, &n}, func() error { e.metrics.RunChanges(state, n); return nil })
	}
	if err != nil {
		e.log.Warn("metrics: the changes of a run not counted", "run_id", r.ID, "err", err)
	}
}

// pause is where a test holds a step: "begun" – the stage is open and nothing is done, "done" – everything is done
// and not written.
func (e *Engine) pause(r runRow, point string) {
	if e.pauseHook != nil {
		e.pauseHook(string(r.State), point)
	}
}

// acts says a stage does something outside the database: asks the model, calls an action, posts an answer.
func (s State) acts() bool { return s == Modeling || s == Executing || s == Responding }

// ownStage says whether the open row of the stage is of this attempt: opened by the transition into the stage or by
// an attempt that only waited its turn. In a stage that acts the row is taken once: what a core that died, or gave
// the step away, did under it has to look like the past to whoever comes next. errTaken – the job is not of this
// core any more, and the row of another.
func (e *Engine) ownStage(ctx context.Context, r runRow, job *rivertype.JobRow) (bool, error) {
	if r.StageSeq == 0 || r.StageJob != r.JobAttempt {
		return false, nil
	}
	if err := ownJob(ctx, e.pool, job); err != nil || !r.State.acts() {
		return err == nil, err
	}
	tag, err := e.pool.Exec(ctx, `UPDATE run_steps SET begun = true WHERE run_id = $1 AND seq = $2 AND status = 'running' AND NOT begun`, r.ID, r.StageSeq)
	return tag.RowsAffected() > 0, err
}

// openStage starts the row of the stage for this attempt: the first attempt of a stage has it from
// the transition into it; a repeated attempt, or an attempt after a crashed process, gets a new row of
// the same entry, and whatever the crashed attempt left open is interrupted. The row counts attempts by itself: the
// number of the queue comes again after a handover, and a call made under the same number would not be seen.
func (e *Engine) openStage(ctx context.Context, r *runRow, job *rivertype.JobRow) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// held until the row is open: whoever takes the job over closes it after that
	if err := ownJob(ctx, tx, job); err != nil {
		return err
	}
	if later, err := laterJob(ctx, tx, r.ID, job.ID); err != nil {
		return err
	} else if later {
		return errTaken // the step ended, and only the queue does not know: what is open is of the next one
	}
	if _, err := tx.Exec(ctx, `
		UPDATE run_steps SET status = 'interrupted', finished_at = now(), updated_at = now()
		WHERE run_id = $1 AND status = 'running'`, r.ID); err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `
		WITH e AS (SELECT CASE WHEN $4 > 0 THEN $4 ELSE coalesce(max(entry), 1) END AS entry
		           FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = $2)
		INSERT INTO run_steps (run_id, state, attempt, job_attempt, begun, entry, status, started_at, finished_at)
		SELECT $1, $2, (SELECT coalesce(max(s.attempt), 0) + 1 FROM run_steps s
		                WHERE s.run_id = $1 AND s.kind = 'stage' AND s.state = $2 AND s.entry = e.entry), $3, $5, e.entry, 'running', now(), NULL
		FROM e RETURNING seq, entry, attempt`, r.ID, r.State, job.Attempt, r.StageEntry, r.State.acts()).Scan(&r.StageSeq, &r.StageEntry, &r.StageAttempt)
	if err != nil {
		return err
	}
	r.StageJob = job.Attempt
	return tx.Commit(ctx)
}

// closeStage closes the row of the stage on an error River repeats: failed, interrupted when the
// attempt was cancelled; no next stage. It writes even when the attempt was cancelled, within 2s, and
// touches only its own stage and the steps under it: a stopped run may have opened the next stage already.
// A stage cut to be handed over says so. A stage another core has taken over is paid for and closed already.
func (e *Engine) closeStage(ctx context.Context, r runRow, w *stepWriter, stepErr error) {
	handed, text := driver.HandingOver(ctx), stepErr.Error()
	if handed {
		text = driver.ErrHandover.Error()
	}
	status := stepFailed
	if ctx.Err() != nil {
		status = stepInterrupted
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepWriteTimeout)
	defer cancel()
	err := pgx.BeginFunc(wctx, e.pool, func(tx pgx.Tx) error {
		var taken bool
		if err := tx.QueryRow(wctx, `SELECT status <> 'running' AND coalesce(outcome, '') = '' FROM run_steps WHERE run_id = $1 AND seq = $2 FOR UPDATE`,
			r.ID, r.StageSeq).Scan(&taken); err != nil && !errors.Is(err, pgx.ErrNoRows) || taken {
			return err
		}
		var se *stepError
		if errors.As(stepErr, &se) {
			if err := e.reconcile(wctx, tx, r, w, se.usage, se.err); err != nil {
				return err
			}
			if handed {
				if _, err := tx.Exec(wctx, `UPDATE runs SET handed_model_calls = handed_model_calls + $2, handed_tool_calls = handed_tool_calls + $3 WHERE id = $1`,
					r.ID, se.usage.ModelCalls, se.usage.ToolCalls); err != nil {
					return err
				}
			}
		}
		tag, err := tx.Exec(wctx, `
			UPDATE run_steps
			SET status = CASE WHEN seq = $2 THEN $3 ELSE 'interrupted' END,
			    error = CASE WHEN seq = $2 THEN $4 ELSE error END,
			    finished_at = now(), updated_at = now()
			WHERE run_id = $1 AND status = 'running' AND seq IN (
				WITH RECURSIVE tree AS (
					SELECT seq FROM run_steps WHERE run_id = $1 AND seq = $2
					UNION ALL
					SELECT s.seq FROM run_steps s JOIN tree t ON s.parent_seq = t.seq WHERE s.run_id = $1)
				SELECT seq FROM tree)`, r.ID, r.StageSeq, status, e.mask.In(ctx).String(text))
		if err != nil {
			return err
		}
		if handed && tag.RowsAffected() > 0 {
			if err := e.writeEvent(wctx, tx, journalEvent{Kind: eventHandedOver, RunID: &r.ID, StepSeq: &r.StageSeq, Agent: r.Agent, Scenario: r.Scenario,
				Data: map[string]string{"reason": "drain", "state": string(r.State)}}); err != nil {
				return err
			}
		}
		return w.flush(wctx, tx)
	})
	if err != nil {
		var se *stepError
		errors.As(stepErr, &se)
		var u driver.Usage
		if se != nil {
			u = se.usage
		}
		e.log.Warn("journal: close the stage of a failed attempt", "run_id", r.ID, "state", r.State, "err", err,
			"input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "cost", u.Cost)
	}
}

// isTimeout says a step failed because the model did not answer in time: the driver says so, or the
// step limit ended the job's context.
func isTimeout(ctx context.Context, err error) bool {
	return errors.Is(err, driver.ErrTimeout) ||
		(errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded))
}

// timedOutBefore says an earlier attempt of the job ended in a model timeout.
func timedOutBefore(errs []rivertype.AttemptError) bool {
	for _, e := range errs {
		if strings.HasPrefix(e.Error, timeoutPrefix) {
			return true
		}
	}
	return false
}

// finalWriteTimeout bounds the write of a step's outcome after the step's own context ended.
const finalWriteTimeout = 10 * time.Second

// stepWriteTimeout bounds a write of the journal outside the transition, waiting for a connection included.
const stepWriteTimeout = 2 * time.Second

func (e *Engine) step(ctx context.Context, r runRow, w *stepWriter) (outcome, error) {
	switch r.State {
	case Accepted:
		return outcome{next: Filtering, apply: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE runs SET started_at = coalesce(started_at, now()) WHERE id = $1`, r.ID)
			return err
		}}, nil
	case Filtering:
		return e.filter(ctx, r)
	case Preparing:
		if r.Scn.Transition != nil {
			return e.prepareTransition(ctx, r)
		}
		input := r.Env.Payload
		switch {
		case r.Env.Conversation != nil:
			var err error
			if input, err = e.conversationInput(ctx, r); err != nil {
				return outcome{}, err
			}
		case r.Env.Trigger.Type == TriggerObject, r.Env.Object.ID != "" && r.Scn.Object != nil:
			var err error
			if input, err = e.objectRunInput(ctx, r); err != nil {
				return outcome{}, err
			}
		}
		if len(r.Scn.InputSchema) > 0 {
			if problems := schema.Check(r.Scn.InputSchema, SchemaInput(r.Scn.InputSchema, input)); len(problems) > 0 {
				return outcome{next: Recording, status: StatusFailed,
					errText: "input does not match input_schema: " + strings.Join(problems, "; ")}, nil
			}
		}
		full, done, err := e.gather(ctx, r, w, input)
		if err != nil {
			return outcome{}, err
		}
		if done != nil && done.next != Modeling {
			return *done, nil
		}
		return outcome{next: Modeling, apply: func(ctx context.Context, tx pgx.Tx) error {
			if done != nil {
				if err := done.apply(ctx, tx); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `UPDATE runs SET input = $2 WHERE id = $1`, r.ID, []byte(e.mask.In(ctx).JSON(full)))
			return err
		}}, nil
	case Modeling:
		// a stopped agent does not ask the model again: what waits in the queue ends here with no call
		if off, err := e.held(ctx, e.pool, r.Agent, r.Connection, true); err != nil {
			return outcome{}, err
		} else if off != "" {
			return outcome{next: Recording, status: StatusSuspended, errText: "agent switched off before the model: " + off}, nil
		}
		if out, lost, err := e.noLongerLive(ctx, r, " before the model"); err != nil || lost {
			return out, err
		}
		return e.model(ctx, r, w)
	case Validating:
		return e.validate(ctx, r)
	case Checking:
		if r.Scn.listed() {
			return e.checkList(ctx, r)
		}
		switch {
		case r.Env.Shadow:
			// a connection in shadow does not act, people see the draft – unless the platform let this very
			// action run in shadow
			if ok, err := e.actsInShadow(ctx, r); err != nil {
				return outcome{}, err
			} else if !ok {
				return outcome{next: Responding}, nil
			}
			if _, ok, err := e.actionArgs(r); err != nil {
				return outcome{next: Recording, status: StatusFailed, errText: err.Error()}, nil
			} else if !ok {
				return outcome{next: Responding}, nil
			}
			return outcome{next: Executing}, nil
		case r.Scn.Autonomy == "act" && r.Scn.Action != "":
			if _, ok, err := e.actionArgs(r); err != nil {
				return outcome{next: Recording, status: StatusFailed, errText: err.Error()}, nil
			} else if !ok {
				return outcome{next: Responding}, nil // no draft in the output: an answer, no action
			}
			if nc, off := driver.NotConfigured("tools", e.drv.Tools); off && !strings.HasPrefix(r.Scn.Action, "@") {
				return notConfigured(r.State, nc), nil // nothing to act with: no draft, no wait, no artifact
			}
			if out, stop, err := e.checkAction(ctx, r); stop || err != nil {
				return out, err // no access: no draft, no wait
			}
			if r.Scn.Approval != nil {
				return outcome{next: Approving}, nil
			}
			// a change by the connection of the owner waits for them when they said so or the core cannot tell that
			// it is of the event, whatever the package says
			if need, out, stop, err := e.actionNeed(ctx, r); stop || err != nil {
				return out, err
			} else if need != nil && need.Person {
				return outcome{next: Approving}, nil
			}
			return outcome{next: Executing}, nil
		case r.Scn.Approval != nil:
			return outcome{next: Approving}, nil
		default:
			return outcome{next: Responding}, nil
		}
	case Approving:
		if r.Scn.listed() {
			return e.approveList(ctx, r)
		}
		return e.approve(ctx, r)
	case Executing:
		if r.Scn.listed() {
			return e.executeList(ctx, r, w)
		}
		return e.execute(ctx, r, w)
	case Responding:
		// taken out of the live mode meanwhile, the agent says nothing more, but for what it has done
		if done, err := e.acted(ctx, r); err != nil {
			return outcome{}, err
		} else if !done {
			if out, lost, err := e.noLongerLive(ctx, r, " before the answer"); err != nil || lost {
				return out, err
			}
		}
		m, parts := e.answerParts(r)
		if om, oparts, ok, err := e.outcomeMessage(ctx, r); err != nil {
			return outcome{}, err
		} else if ok {
			m, parts = om, oparts
		}
		out := outcome{next: Recording}
		if r.Env.Conversation != nil {
			text := answerText(m.Text, r.Output)
			var deeds []Part
			if r.Env.Talk {
				var err error
				if deeds, err = e.actionPart(ctx, r); err != nil {
					return outcome{}, err
				}
				if r.Scn.listed() {
					if p, ok, err := e.tailPart(ctx, r, text); err != nil {
						return outcome{}, err
					} else if ok {
						deeds = append(deeds, p)
					}
				}
			}
			out.apply = func(ctx context.Context, tx pgx.Tx) error { return saveAgentMessage(ctx, tx, r, text, deeds...) }
		}
		if r.quiet() {
			return out, nil // people read the answer where they asked
		}
		if r.Env.Shadow && r.Env.Reply == nil {
			return out, nil // shadow without a shadow channel: journal only
		}
		if r.Env.Object.ID != "" && r.Env.Reply == nil {
			return out, nil // a run about an object: people read the answer from the object's stream or the run
		}
		if r.Env.Reply == nil && len(e.drv.Channels) == 0 {
			return out, nil // nowhere to answer (a scenario call, a webhook): the answer stays in the run
		}
		// the delivery of the answer is a step; a failure notice or an approval request is not
		if err := e.deliver(ctx, r, w, m, parts); err != nil {
			var nc *driver.ErrNotConfigured
			if errors.As(err, &nc) {
				return notConfigured(r.State, nc), nil
			}
			if errors.Is(err, driver.ErrRejected) {
				// the channel refused the message itself: asking again gets the same answer
				return outcome{next: Recording, status: StatusFailed, errText: fmt.Sprintf("%s: %v", r.State, err)}, nil
			}
			return outcome{}, err
		}
		return out, nil
	case Recording:
		return e.record(ctx, r)
	}
	return outcome{}, fmt.Errorf("unknown state %q", r.State)
}

// switchedOff returns the state of the switch that stops a run of the agent or its connection, or "".
// A run not begun yet stops at any hold, paused or off; a begun one (past the filter) only at off:
// a pause lets what began finish. Of a pause and an off on the agent and its connection, off wins.
func switchedOff(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, agent, connection string, begun bool) (string, error) {
	var off string
	err := q.QueryRow(ctx, `
		SELECT state FROM switches
		WHERE agent = $1 AND connection IN ('', $2) AND state <> 'on' AND (NOT $3 OR state LIKE 'off\_%')
		ORDER BY (state LIKE 'off\_%') DESC LIMIT 1`, agent, connection, begun).Scan(&off)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return off, err
}

// suspended ends a run of a paused or switched-off agent at the filter, and of a switched-off one when
// the switch is checked again before the model and steps 7 and 8 (begun).
func (e *Engine) suspended(ctx context.Context, r runRow, when string, begun bool) (outcome, bool, error) {
	off, err := e.held(ctx, e.pool, r.Agent, r.Connection, begun)
	if err != nil {
		return outcome{}, false, err
	}
	if off != "" {
		what := "agent switched off"
		switch {
		case strings.HasPrefix(off, "paused_organization"):
			what = "organization read only"
		case strings.HasPrefix(off, "off_organization"):
			what = "organization stopped"
		case strings.HasPrefix(off, "paused_"):
			what = "agent paused"
		}
		return outcome{next: Recording, status: StatusSuspended, errText: what + when + ": " + off}, true, nil
	}
	return e.noLongerLive(ctx, r, when)
}

// noLongerLive ends a live run whose connection lost its live mode since the run was accepted.
func (e *Engine) noLongerLive(ctx context.Context, r runRow, when string) (outcome, bool, error) {
	lost, err := grantLost(ctx, e.pool, r.Agent, r.Connection, r.Env.Shadow)
	if err != nil || !lost {
		return outcome{}, false, err
	}
	return outcome{next: Recording, status: StatusSuspended, errText: "the connection is no longer live" + when}, true, nil
}

// acted says whether the run called its action: its answer then tells people what was done.
func (e *Engine) acted(ctx context.Context, r runRow) (bool, error) {
	var yes bool
	err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM drafts WHERE run_id = $1 AND called_at IS NOT NULL)`, r.ID).Scan(&yes)
	return yes, err
}

// grantLost says a live run's connection is no longer live: the grant was revoked or turned to
// shadow after the run was accepted. A run in shadow loses nothing: it never acts.
func grantLost(ctx context.Context, q Querier, agent, connection string, shadow bool) (bool, error) {
	if shadow {
		return false, nil
	}
	cv, err := ConnectionVersion(ctx, q, agent, connection)
	if err != nil {
		return false, err
	}
	return cv.Mode != EffActive, nil
}

func (e *Engine) filter(ctx context.Context, r runRow) (outcome, error) {
	if d := r.Env.Denied; d != nil {
		return outcome{next: Recording, status: StatusSuspended, errText: "entitlement " + d.Entitlement + ": " + d.Reason}, nil
	}
	if out, off, err := e.suspended(ctx, r, "", false); err != nil || off {
		return out, err
	}
	if r.IdemKey != "" {
		if _, err := e.pool.Exec(ctx, `INSERT INTO idempotency (key, run_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			r.IdemKey, r.ID); err != nil {
			return outcome{}, err
		}
		var owner uuid.UUID
		if err := e.pool.QueryRow(ctx, `SELECT run_id FROM idempotency WHERE key = $1`, r.IdemKey).Scan(&owner); err != nil {
			return outcome{}, err
		}
		if owner != r.ID && r.Scn.Idempotency != "update" {
			return outcome{next: Recording, status: StatusSkipped, errText: "duplicate of run " + owner.String()}, nil
		}
	}
	return outcome{next: Preparing}, nil
}

// clockOf is the time a run came, for its model: "stuck for a week" cannot be told without today. The same on every
// attempt. A conversation and a step over an object go without it: their models are asked about what lies before them.
func (e *Engine) clockOf(r runRow) time.Time {
	if r.Env.Conversation != nil || r.Env.Trigger.Type == TriggerObject {
		return time.Time{}
	}
	return r.ReceivedAt.In(e.loc)
}

func (e *Engine) model(ctx context.Context, r runRow, w *stepWriter) (outcome, error) {
	if r.Stopped { // while a change of the model was on its way: the change ended, nothing else begins
		return stoppedList(r), nil
	}
	area, err := e.areaOf(ctx, r.Agent, objectID(r.Env))
	if err != nil {
		return outcome{}, err
	}
	if o := objectID(r.Env); o != nil {
		area.object = *o
	}
	docs, err := e.fillDocs(ctx, r.Docs, "", area, r.Input)
	if err != nil {
		return outcome{}, err
	}
	r.Docs = docs
	ask, err := e.askedOf(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	req := driver.StepRequest{
		RunID: r.ID.String(), Agent: r.Agent, Scenario: r.Scenario, ModelClass: r.Scn.ModelClass, Params: r.Scn.ModelParams,
		Instructions: withGathered(r.Scn, withEarlier(ask.instructions(outcomeInstructions(r.Scn, Prompt(r.Scn.Instructions, r.Docs, r.Params))), r.Input)), Input: r.Input,
		OutputSchema: ask.schema(outcomeSchema(r.Scn)), Now: e.clockOf(r),
		Tools: r.Scn.Tools, MaxSteps: r.Scn.MaxSteps, MaxToolCalls: r.Scn.MaxToolCalls,
		ToolCallsSpent: r.Usage.ToolCalls - r.HandedTools, ModelCallsSpent: r.Usage.ModelCalls - r.HandedModel, Traceparent: r.Env.Trace.Traceparent(),
		Progress: e.observe(ctx, r, w),
	}
	req.TokensMax, _ = e.tokenLimit(r.Scn)
	req.TokensSpent = r.Usage.InputTokens + r.Usage.OutputTokens
	files := r.Env.Object.ID != "" && slices.Contains(r.Scn.Tools, BuiltinFiles)
	if files {
		// the draft of a published agent has files to read, and one with a long knowledge file: the rest is in the input
		link, err := linkOf(ctx, e.pool, uuid.MustParse(r.Env.Object.ID))
		if err != nil {
			return outcome{}, err
		}
		if files = link != nil; !files {
			o, err := e.loadObject(ctx, e.pool, r.Env.Object.ID, false)
			if err != nil {
				return outcome{}, err
			}
			_, files = shortState(o.Fields, o.State)
		}
	}
	connects := slices.Contains(r.Scn.Tools, BuiltinConnect)
	if connects {
		// a draft that makes no package yet has only the systems of the installation to connect: without any,
		// offered the tool, a model calls it in vain
		var broken *trialFailure
		if _, err := e.connectionsOf(ctx, r.Agent, r.Env.Object.ID); errors.As(err, &broken) {
			open, err := e.Systems(ctx)
			if err != nil {
				return outcome{}, err
			}
			connects = e.systems != nil && len(open) > 0
		} else if err != nil {
			return outcome{}, err
		}
	}
	links, err := e.readsLinks(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	// the texts people attached: whole as they fit, else their ends and a tool to open the rest
	images, err := e.stepImages(ctx, r.Input)
	if err != nil {
		return outcome{}, err
	}
	var texts attachedTexts
	var left *readBudget
	reads := false
	if object, err := uuid.Parse(r.Env.Object.ID); err == nil && r.Env.Conversation != nil {
		texts = objectTexts{q: e.pool, object: object, hide: r.TakesKeys}
		if left, reads, err = e.carry(ctx, r.Scn, &req, texts, images); err != nil {
			return outcome{}, err
		}
		// a package whose tools the installation cannot serve fails as it did, and not half done
		reads = reads && r.Scn.Memory == "object" && (e.drv.Tools != nil || len(declaredTools(r.Scn.Tools)) == 0)
		if !bytes.Equal(req.Input, r.Input) {
			if _, err := e.pool.Exec(ctx, `UPDATE runs SET input = $2 WHERE id = $1`, r.ID, []byte(req.Input)); err != nil {
				return outcome{}, err
			}
			r.Input = req.Input
		}
	} else {
		req.Attachments = images
	}
	req.Instructions = withFileNotes(req.Instructions, len(req.Attachments) > 0, reads)
	if reads {
		req.Tools = append(slices.Clone(req.Tools), ReadTool) // the driver offers the port when the step has tools
		req.Extra, req.ExtraSteps = []string{ReadTool}, readSteps
	}
	if len(r.Scn.Tools) > 0 && (e.drv.Tools != nil || files || connects || links) || reads {
		scope := e.toolScope(r, driver.ViaLoop)
		scope.Reads, scope.ReadsMax = runSink{e: e, run: r.ID.String(), stage: r.StageSeq, attempt: r.StageAttempt}, e.sourcesMax
		var port driver.ScopedTools = noTools{}
		// a scenario with built-in functions alone has no tool to resolve: a made-up name is told to the model,
		// it does not end the run
		if e.drv.Tools != nil && len(declaredTools(r.Scn.Tools)) > 0 {
			port = e.drv.Tools.For(scope)
		}
		if files {
			port = filesPort{ScopedTools: port, files: e, object: r.Env.Object.ID, scope: scope, mask: e.mask.JSON, had: hadOf(r.Input)}
		}
		if e.trials != nil && r.Env.Object.ID != "" && slices.Contains(r.Scn.Tools, BuiltinTrial) {
			port = trialPort{ScopedTools: port, trials: e.trials, object: r.Env.Object.ID, scope: scope, mask: e.mask.JSON, owner: e.trialOwner(r), reads: new(int)}
		}
		if connects {
			port = newConnectPort(port, e.connections(r), scope, e.mask.JSON)
		}
		if links {
			p := newLinkPort(port, e.linkReader(r), scope, e.mask.JSON)
			if left != nil && left.told {
				p.spent.tokens = left
			}
			port = p
		}
		if reads {
			port = newReadPort(port, texts, left, scope, e.mask.JSON)
		}
		var made []loopRow
		if len(r.Scn.Loop) > 0 && e.drv.Tools != nil {
			p, rows, err := e.newChangePort(ctx, port, r, w)
			if err != nil {
				return outcome{}, err
			}
			port, made = p, rows
		}
		req.ToolPort = ownPort{ScopedTools: port, e: e, r: r}
		// a new attempt knows what earlier ones read, without calling again
		calls, err := e.readCalls(ctx, r.ID.String())
		if err != nil {
			return outcome{}, err
		}
		req.Sources = readSources(calls)
		if len(made) > 0 {
			if err := e.staleReads(ctx, r.ID, calls, req.Sources); err != nil {
				return outcome{}, err
			}
		}
		// what the model read of the files by the tool of the core is not taken from what the package allows
		req.ToolCallsSpent -= countReads(calls)
		// every attempt and every entry: a call of an earlier one with an unknown outcome stops the run
		// before the model could repeat it; the done ones go to the model as "already done"
		if out, stop, err := e.toolHistory(ctx, r, &req); err != nil || stop {
			return out, err
		}
		req.AlreadyDone = append(req.AlreadyDone, loopHistory(made)...)
	}
	err = e.resetAnswer(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	if len(r.Error) > len(validationPrefix) && r.Error[:len(validationPrefix)] == validationPrefix {
		req.Feedback = feedback(r.Error[len(validationPrefix):], r.Output)
		req.Rejected = withSaid(withOutcome(r.Output, r.OutcomeSaid), r.Said)
	}
	w.instructions(req.Instructions)
	res, err := e.drv.Model.Run(ctx, req)
	res.Output = e.mask.In(ctx).JSON(res.Output)
	var nc *driver.ErrNotConfigured
	if errors.As(err, &nc) {
		return notConfigured(r.State, nc), nil
	}
	if errors.Is(err, errRunStopped) {
		var said cancelData
		if qerr := e.pool.QueryRow(ctx, `SELECT data FROM journal_events WHERE run_id = $1 AND kind = $2 ORDER BY id LIMIT 1`, r.ID, eventCancelled).Scan(&said); qerr != nil {
			return outcome{}, qerr
		}
		r.StoppedBy, r.StoppedReason = said.By, said.Reason
		out := stoppedList(r)
		out.usage = &stepError{err: err, usage: res.Usage}
		return out, nil
	}
	if o := e.over(r.Scn, err); o != nil {
		return e.stopped(r, w, *o, err, res.Usage), nil
	}
	if errors.Is(err, driver.ErrRejected) {
		// asking again gets the same refusal: the run fails now, not after every retry
		return outcome{next: Recording, status: StatusFailed, errText: fmt.Sprintf("%s: %v", r.State, err),
			usage: &stepError{err: err, usage: res.Usage}}, nil
	}
	for _, final := range []error{driver.ErrOutcomeUnknown, driver.ErrNotConnected} {
		if errors.Is(err, final) {
			// a call that may have been done, or a ref no server serves: repeating cannot help, people decide
			return outcome{next: Recording, status: StatusFailed, errText: fromError(err, final),
				usage: &stepError{err: err, usage: res.Usage}}, nil
		}
	}
	if err != nil {
		return outcome{}, &stepError{err: err, usage: res.Usage}
	}
	return outcome{next: Validating, apply: func(ctx context.Context, tx pgx.Tx) error {
		// first: the lock of the stage row comes before the lock of the run
		if err := e.reconcile(ctx, tx, r, w, res.Usage, nil); err != nil {
			return err
		}
		// what the model said the result was is not the output: every attempt writes it, the record reads it
		output, named := takeOutcome(r.Scn, res.Output)
		output, more := takeSaid(output)
		if res.ToolsEnded != "" && res.ToolsEnded != driver.EndedRound {
			if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventToolsEnded, RunID: &r.ID, StepSeq: stageSeq(r), Agent: r.Agent, Scenario: r.Scenario,
				Data: map[string]string{"reason": res.ToolsEnded}}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE runs SET output = $2, outcome_said = $3, said = $4 WHERE id = $1`, r.ID, []byte(e.mask.In(ctx).JSON(output)), named, more)
		return err
	}}, nil
}

// feedback is what the model is told of an answer that was refused. Its changes are not kept, and a model that
// sends only what it corrected would lose the rest of them.
func feedback(problem string, output json.RawMessage) []string {
	out := []string{problem}
	if ops, err := stateOps(output); err == nil && len(ops) > 0 {
		out = append(out, "nothing of that answer was saved: send all of its state_ops again, the right ones too")
	}
	return out
}

// maxAnswers is how many answers a run may give before it is invalid: the first and two corrected ones.
// A slip of the form takes one, what the checks of the result find takes the other.
const maxAnswers = 3

// validate checks the output against the scenario schema; an answer that fails goes back to the model
// with what is wrong, up to maxAnswers.
// With an object, the model's state_ops must fit its schema too, and they are saved here: a run with
// an approval or one that is cancelled never reaches step 9, the state must not wait for it.
func (e *Engine) validate(ctx context.Context, r runRow) (outcome, error) {
	problem := checkOutput(r.Output, r.Scn.OutputSchema)
	withObject := problem == "" && r.Scn.Memory == "object" && r.Env.Object.ID != ""
	formed := problem == ""
	if withObject {
		var after *objectRow
		if after, problem = e.checkStateOps(ctx, r); problem == "" && r.Env.Conversation != nil {
			var err error
			if problem, err = e.checkStarts(ctx, r, after); err != nil {
				return outcome{}, err
			}
		}
	}
	if problem != "" && r.Usage.FinishReason == "length" {
		problem += fmt.Sprintf(" (model stopped at the output limit; reasoning tokens so far: %d)", r.Usage.ReasoningTokens)
	}
	// the checks of the result go after its schema; their event is written whatever they find
	var checked func(ctx context.Context, tx pgx.Tx) error
	if problem == "" && r.Scn.Checks != nil {
		res, err := e.checkResult(ctx, r)
		checked = func(ctx context.Context, tx pgx.Tx) error { return e.writeEvent(ctx, tx, res.event(r)) }
		if err != nil {
			return outcome{next: Recording, status: StatusFailed, errText: "checks of the result: " + err.Error(), apply: checked}, nil
		}
		if len(res.Problems) > 0 {
			problem = strings.Join(res.Problems, "\n- ")
		}
	}
	if problem == "" {
		return outcome{next: Checking, apply: func(ctx context.Context, tx pgx.Tx) error {
			if checked != nil {
				if err := checked(ctx, tx); err != nil {
					return err
				}
			}
			if withObject {
				if err := e.applyStateOps(ctx, tx, r); err != nil {
					return err
				}
			}
			if err := e.applySaid(ctx, tx, r); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE runs SET error = '' WHERE id = $1`, r.ID)
			return err
		}}, nil
	}
	// every answer enters this stage once, whatever the attempts of the job
	if r.StageEntry >= maxAnswers {
		// the words of a turn of a conversation are worth keeping without its changes: people see that these
		// were not saved, and neither are the scenarios started that would read them
		if formed && withObject && r.Env.Conversation != nil && r.Env.Trigger.Type == "message" {
			if ops, err := stateOps(r.Output); err == nil && len(ops) > 0 {
				if out, ok := e.withoutChanges(ctx, r, problem, checked); ok {
					return out, nil
				}
			}
		}
		return outcome{next: Recording, status: StatusInvalid, errText: validationPrefix + problem, apply: checked}, nil
	}
	return outcome{next: Modeling, errText: validationPrefix + problem, apply: checked}, nil
}

// withoutChanges is the answer with its changes dropped; false when it is not right even so.
func (e *Engine) withoutChanges(ctx context.Context, r runRow, problem string, checked func(context.Context, pgx.Tx) error) (outcome, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(r.Output, &obj) != nil {
		return outcome{}, false
	}
	obj["state_ops"] = json.RawMessage(`[]`)
	output, err := json.Marshal(obj)
	if err != nil || checkOutput(output, r.Scn.OutputSchema) != "" {
		return outcome{}, false
	}
	r.Output = output
	if r.Scn.Checks != nil {
		if res, err := e.checkResult(ctx, r); err != nil || len(res.Problems) > 0 {
			return outcome{}, false
		}
	}
	if answerText(e.answer(r).Text, output) == "" {
		return outcome{}, false
	}
	kept := maps.Clone(r.Said)
	delete(kept, StartField)
	delete(kept, OfferField)
	return outcome{next: Checking, errText: validationPrefix + problem, apply: func(ctx context.Context, tx pgx.Tx) error {
		if checked != nil {
			if err := checked(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE runs SET output = $2, said = $3 WHERE id = $1`, r.ID, []byte(output), kept); err != nil {
			return err
		}
		r.Said = kept
		if err := e.applySaid(ctx, tx, r); err != nil {
			return err
		}
		return putPartTx(ctx, tx, r, unsaved(e.mask.In(ctx).String(problem)))
	}}, true
}

// checkOutput validates the output against the scenario output schema.
func checkOutput(output, outputSchema json.RawMessage) string {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(output, &obj); err != nil {
		return "output is not a JSON object"
	}
	if len(outputSchema) == 0 {
		return ""
	}
	if problems := schema.Check(outputSchema, output); len(problems) > 0 {
		return strings.Join(problems, "; ")
	}
	return ""
}

func (e *Engine) approve(ctx context.Context, r runRow) (outcome, error) {
	var told bool
	var waitID, draftID uuid.UUID
	var fp string
	var deadline time.Time
	if out, off, err := e.suspended(ctx, r, " before approval", true); err != nil || off {
		return out, err
	}
	err := e.pool.QueryRow(ctx, `
		SELECT w.id, w.draft_id, d.fingerprint, w.deadline, w.asked_at IS NOT NULL
		FROM waits w JOIN drafts d ON d.id = w.draft_id
		WHERE w.run_id = $1 AND w.state = 'open'`, r.ID).Scan(&waitID, &draftID, &fp, &deadline, &told)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// the access may have been taken back since the check: no draft people would approve in vain
		if out, stop, err := e.checkAction(ctx, r); stop || err != nil {
			return out, err
		}
		// waits.create: an installation that does not let agents ask people ends the run here
		if d, err := e.waitAllowed(ctx, r); err != nil {
			return outcome{}, err
		} else if d != nil {
			return outcome{next: Recording, status: StatusSuspended, errText: d.Error()}, nil
		}
		need, out, stop, err := e.actionNeed(ctx, r)
		if stop || err != nil {
			return out, err
		}
		approval := r.approval()
		if r.Scn.Transition == nil && !r.quiet() && need == nil {
			// people answer in a chat: without one nobody could, so no draft and no wait
			m := driver.Message{Identities: r.Identities, Target: r.target()}
			var nc *driver.ErrNotConfigured
			if _, err := e.channelFor(&m); errors.As(err, &nc) {
				return notConfigured(r.State, nc), nil
			}
		}
		args, _, err := e.actionArgs(r)
		if err != nil {
			return outcome{next: Recording, status: StatusFailed, errText: err.Error()}, nil
		}
		fp, err = Fingerprint(args)
		if err != nil {
			return outcome{}, err
		}
		summary, err := e.publishSummary(ctx, r, args)
		if out, refused := publishRefused(err); refused {
			return out, nil
		} else if err != nil {
			return outcome{}, err
		}
		timeout := time.Duration(approval.Timeout)
		if timeout == 0 {
			timeout = defaultApprovalTimeout
		}
		onTimeout := approval.OnTimeout
		if onTimeout == "" {
			onTimeout = "cancel"
		}
		waitID, draftID, deadline = uuid.New(), uuid.New(), e.now().Add(timeout)
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			return outcome{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		// people may have answered another core meanwhile: a second wait would stay for ever
		if err := own(ctx, tx, r); err != nil {
			return outcome{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO drafts (id, run_id, action, fingerprint, initiator, summary, access_id, bound) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			draftID, r.ID, []byte(e.mask.In(ctx).JSON(args)), fp, r.Env.Initiator.ID, summary, need.access(), need.bound()); err != nil {
			return outcome{}, err
		}
		if r.Env.Conversation != nil {
			// the draft is the agent's turn: the next message is read against it
			if err := saveAgentMessage(ctx, tx, r, answerText(e.answer(r).Text, r.Output)); err != nil {
				return outcome{}, err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
			VALUES ($1, $2, 'approval', $3, $4, $5, 'open')`, waitID, r.ID, draftID, deadline, onTimeout); err != nil {
			return outcome{}, err
		}
		if err := e.emitWait(ctx, tx, r, waitID); err != nil {
			return outcome{}, err
		}
		if _, err := e.client.InsertTx(ctx, tx, deadlineArgs{WaitID: waitID.String(), Org: r.Org},
			&river.InsertOpts{ScheduledAt: deadline}); err != nil {
			return outcome{}, err
		}
		if tr := r.Scn.Transition; tr != nil {
			// people see exactly what they confirm: the action and its parameters, with the fingerprint
			if _, err := appendEvent(ctx, tx, uuid.MustParse(r.Env.Object.ID), "wait.opened", WaitView{
				ID: waitID.String(), RunID: r.ID.String(), From: tr.From, To: tr.To, Tool: r.Scn.Action, Action: args,
				Fingerprint: fp, Deadline: deadline, Approvers: approval.Approvers, Initiator: r.Env.Initiator.ID, Summary: summary, Change: need.change(),
			}); err != nil {
				return outcome{}, err
			}
		}
		if r.Env.Talk {
			to, _ := streamOf(r.Env)
			if _, err := to.append(ctx, tx, "wait.opened", WaitView{ID: waitID.String(), RunID: r.ID.String(), Tool: r.Scn.Action,
				Action: e.mask.In(ctx).JSON(args), Fingerprint: fp, Deadline: deadline, Approvers: approval.Approvers, Initiator: r.Env.Initiator.ID,
				Distinct: approval.DistinctApprover, Change: need.change()}); err != nil {
				return outcome{}, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return outcome{}, err
		}
	case err != nil:
		return outcome{}, err
	}
	if told {
		return outcome{stay: true}, nil // an earlier attempt asked and was lost after it
	}
	if err := own(ctx, e.pool, r); err != nil {
		return outcome{}, err
	}
	if told, err := e.tellOwner(ctx, r, draftID); err != nil {
		return outcome{}, err
	} else if told {
		return e.asked(ctx, waitID), nil // the owner answers in the UI: a chat gets the link
	}
	if r.quiet() {
		return e.asked(ctx, waitID), nil // people answer in the talk or among the waits, no channel is asked
	}
	var action json.RawMessage
	if err := e.pool.QueryRow(ctx, `SELECT action FROM drafts WHERE id = $1`, draftID).Scan(&action); err != nil {
		return outcome{}, err
	}
	if r.Scn.Transition != nil {
		return e.asked(ctx, waitID), nil // people answer in the UI of the object, there is no chat to ask in
	}
	if _, err := e.askApproval(ctx, driver.ApprovalRequest{
		Message: driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities,
			Target: r.target(), Text: e.answer(r).Text},
		WaitID: waitID.String(), DraftID: draftID.String(), Fingerprint: fp, Action: action, Deadline: deadline,
	}); err != nil {
		return outcome{}, err
	}
	return e.asked(ctx, waitID), nil
}

// asked leaves the run to people and remembers that they were asked, also when the attempt was cut right after.
func (e *Engine) asked(ctx context.Context, wait uuid.UUID) outcome {
	err := outage.Patiently(context.WithoutCancel(ctx), outage.Patience, stepWriteTimeout, func(ctx context.Context) error {
		_, err := e.pool.Exec(ctx, `UPDATE waits SET asked_at = now() WHERE id = $1`, wait)
		return err
	})
	if err != nil {
		// the step ends all the same: done again for the mark alone, it would ask people twice
		e.log.Warn("that people were asked is not remembered", "wait", wait, "err", err)
	}
	return outcome{stay: true}
}

// closeFailedWait closes the open wait of a run that fails while it waits: nobody could answer it any more.
func closeFailedWait(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE waits SET state = 'cancelled', resolved_by = 'charter', resolved_at = now() WHERE run_id = $1 AND state = 'open'`, id)
	return err
}

// execute calls the action at most once. The call is marked in the database before
// it starts; a repeated step that finds the mark does not call again: the outcome is unknown and
// goes to people. Only a call the driver reports as not sent is repeated.
func (e *Engine) execute(ctx context.Context, r runRow, w *stepWriter) (outcome, error) {
	if out, done, err := e.executeChange(ctx, r, w); done || err != nil {
		return out, err
	}
	if out, off, err := e.suspended(ctx, r, " before the action", true); err != nil || off {
		return out, err
	}
	if r.Scn.Action == ActionPublish {
		return e.executePublish(ctx, r, w)
	}
	if nc, off := driver.NotConfigured("tools", e.drv.Tools); off {
		return notConfigured(r.State, nc), nil // tools went away while people approved: nothing is called
	}
	if driver.HandingOver(ctx) {
		return outcome{}, driver.ErrHandover
	}
	// from the mark to the outcome the action is not cut by a core that stops: half of it is an unknown outcome
	ctx, finished := driver.Finish(ctx, 0)
	defer finished()
	// with an approval the action runs with the approved draft, exactly; without one, with the output
	d, hasDraft, err := e.stepDraft(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	if !hasDraft {
		args, _, err := e.actionArgs(r)
		if err != nil {
			return outcome{next: Recording, status: StatusFailed, errText: err.Error()}, nil
		}
		fp, err := Fingerprint(args)
		if err != nil {
			return outcome{}, err
		}
		// one id for every attempt of the run, as for a change of a system: two of them at once make one call
		d = draftRow{ID: uuid.NewSHA1(r.ID, []byte("action")), Action: args, Fingerprint: fp}
	}
	var marked bool
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if err := own(ctx, tx, r); err != nil {
			return err
		}
		if err := stillGoing(ctx, tx, r); err != nil {
			return err
		}
		if !hasDraft {
			if _, err := tx.Exec(ctx, `INSERT INTO drafts (id, run_id, action, fingerprint, initiator) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (id) DO NOTHING`, d.ID, r.ID, []byte(e.mask.In(ctx).JSON(d.Action)), d.Fingerprint, r.Env.Initiator.ID); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE drafts SET called_at = now() WHERE id = $1 AND called_at IS NULL`, d.ID)
		marked = tag.RowsAffected() > 0
		return err
	}); err != nil {
		return outcome{}, err
	}
	if !marked {
		return unknownOutcome("the previous attempt was interrupted"), nil
	}
	if err := e.acting(ctx, r); err != nil {
		return outcome{}, err
	}
	w.start(ctx, kindAction, "action", r.Scn.Action, time.Time{}, string(d.Action))
	scope := e.toolScope(r, driver.ViaAction)
	scope.Approved = d.ApprovedKind == approvedByPerson
	res, err := e.drv.Tools.Call(driver.AtMostOnce(ctx), scope, r.Scn.Action, d.Action)
	res = openText(e.mask.In(ctx).JSON(res))
	var te *driver.ToolError
	var nc *driver.ErrNotConfigured
	switch {
	case err == nil:
		w.end(ctx, kindAction, "action", r.Scn.Action, stepOK, "", time.Time{}, string(res))
	case errors.Is(err, driver.ErrDenied), errors.Is(err, driver.ErrNotConnected), errors.As(err, &nc):
		// refused before anything left the core: final, the draft is not called
		if uerr := e.uncall(ctx, d.ID); uerr != nil {
			return outcome{}, uerr
		}
		out := outcome{next: Recording, status: StatusFailed, errText: "not done: " + err.Error()}
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, out.errText, time.Time{}, out.errText)
		return out, nil
	case errors.Is(err, driver.ErrNotSent):
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, err.Error(), time.Time{}, err.Error())
		if uerr := e.uncall(ctx, d.ID); uerr != nil {
			return outcome{}, uerr
		}
		if errors.Is(err, driver.ErrKeyRefused) && r.JobAttempt >= 2 {
			// the key was read again before this attempt and the server refused it again: people fix it
			return outcome{next: Recording, status: StatusFailed, errText: "not sent: " + driver.ErrKeyRefused.Error()}, nil
		}
		return outcome{}, err // nothing left the core: the step may run again
	case errors.As(err, &te):
		out := outcome{next: Recording, status: StatusFailed, errText: "action failed, the tool answered: " + te.Text}
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, out.errText, time.Time{}, out.errText)
		return out, nil
	default:
		out := unknownOutcome(err.Error())
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, out.errText, time.Time{}, out.errText)
		return out, nil
	}
	return outcome{next: Responding, apply: func(ctx context.Context, tx pgx.Tx) error { return e.keepAction(ctx, tx, r, d, res) }}, nil
}

// keepAction writes what an action that is done answered with, and what follows from it.
func (e *Engine) keepAction(ctx context.Context, tx pgx.Tx, r runRow, d draftRow, res json.RawMessage) error {
	var ref struct {
		Ref string `json:"ref"`
	}
	_ = json.Unmarshal(res, &ref)
	if ref.Ref == "" {
		ref.Ref, _ = Fingerprint(res)
	}
	if _, err := tx.Exec(ctx, `UPDATE drafts SET result = $2 WHERE id = $1`, d.ID, []byte(res)); err != nil {
		return err
	}
	// the result stands once the action is done, whatever happens to the answer after it
	if err := actionOutcome(ctx, tx, r); err != nil {
		return err
	}
	if r.Scn.Transition != nil {
		return finishTransition(ctx, tx, r, res, d.approver(r))
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO artifacts (id, run_id, agent, object_key, system, ref) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT DO NOTHING`, uuid.New(), r.ID, r.Agent, r.ObjectKey, "tool:"+r.Scn.Action, ref.Ref)
	return err
}

// checkAction asks the tools port whether the action of the run may be called, before a draft: a
// refusal ends the run, a key that cannot be read now repeats the step.
func (e *Engine) checkAction(ctx context.Context, r runRow) (outcome, bool, error) {
	if r.Scn.Action == "" || strings.HasPrefix(r.Scn.Action, "@") || e.drv.Tools == nil {
		return outcome{}, false, nil
	}
	if _, off := driver.NotConfigured("tools", e.drv.Tools); off {
		return outcome{}, false, nil
	}
	err := e.drv.Tools.Check(ctx, e.toolScope(r, driver.ViaAction), r.Scn.Action)
	var nc *driver.ErrNotConfigured
	switch {
	case err == nil:
		return outcome{}, false, nil
	case errors.As(err, &nc):
		return notConfigured(r.State, nc), true, nil
	case errors.Is(err, driver.ErrDenied), errors.Is(err, driver.ErrNotConnected):
		return outcome{next: Recording, status: StatusFailed, errText: "not done: " + err.Error()}, true, nil
	}
	return outcome{}, false, err
}

// shadowActs is the tools port that knows which actions the platform lets run in shadow.
type shadowActs interface {
	ActsInShadow(ctx context.Context, s driver.ToolScope, tool string) bool
}

// actsInShadow says whether the action of a run in shadow runs: its access has in_shadow, the scenario
// asks no person, and the platform granted the connection its shadow – one without a grant never acts, nor
// one its owner turned off. A
// talk in shadow never does: it says so to the person.
func (e *Engine) actsInShadow(ctx context.Context, r runRow) (bool, error) {
	if r.Env.Talk || r.Scn.Autonomy != "act" || r.Scn.Action == "" || r.Scn.Approval != nil || r.Scn.Transition != nil || strings.HasPrefix(r.Scn.Action, "@") {
		return false, nil
	}
	p, ok := e.drv.Tools.(shadowActs)
	if !ok || !p.ActsInShadow(ctx, e.toolScope(r, driver.ViaAction), r.Scn.Action) {
		return false, nil
	}
	cv, err := ConnectionVersion(ctx, e.pool, r.Agent, r.Connection)
	if err != nil {
		return false, err
	}
	return cv.Mode == EffShadow && !cv.Grant.OffByOwner, nil
}

// startedCalls is the history of calls with side effects the tools port keeps for the model loop.
type startedCalls interface {
	Unknown(ctx context.Context, runID, state string) (*tools.StartedCall, error)
	Done(ctx context.Context, runID, state string) ([]tools.StartedCall, error)
}

// toolHistory reads the calls earlier attempts and entries of the stage made.
func (e *Engine) toolHistory(ctx context.Context, r runRow, req *driver.StepRequest) (outcome, bool, error) {
	h, ok := e.drv.Tools.(startedCalls)
	if !ok {
		return outcome{}, false, nil
	}
	u, err := h.Unknown(ctx, r.ID.String(), string(r.State))
	if err != nil {
		return outcome{}, false, err
	}
	if u != nil {
		_ = e.ToolEvent(context.WithoutCancel(ctx), tools.Event{Kind: tools.EventOutcomeUnknown, RunID: r.ID.String(), StageSeq: r.StageSeq,
			Agent: r.Agent, Scenario: r.Scenario, Data: map[string]any{"function": u.Function, "server": u.Server, "args_fp": u.ArgsFP,
				"previous_attempt": map[string]int{"entry": u.Entry, "attempt": u.Attempt}}})
		return outcome{next: Recording, status: StatusFailed,
			errText: "tool call outcome unknown, check by hand: " + u.Function}, true, nil
	}
	done, err := h.Done(ctx, r.ID.String(), string(r.State))
	if err != nil {
		return outcome{}, false, err
	}
	for _, c := range done {
		d := driver.DoneCall{Tool: c.Function, Args: c.Args}
		if c.Outcome != nil && *c.Outcome == tools.OutcomeToolError {
			d.Failed = c.Result
		} else {
			d.Result = c.Result
		}
		req.AlreadyDone = append(req.AlreadyDone, d)
	}
	return outcome{}, false, nil
}

// toolScope is the scope of the tools of a run in its current stage.
func (e *Engine) toolScope(r runRow, via driver.CallPath) driver.ToolScope {
	s := driver.ToolScope{RunID: r.ID.String(), State: string(r.State), StageSeq: r.StageSeq, Entry: r.StageEntry,
		Attempt: r.StageAttempt, Agent: r.Agent, Scenario: r.Scenario, Via: via, Shadow: r.Env.Shadow, Initiator: r.Env.Initiator.ID,
		Version: r.Version, Functions: r.Scn.Functions, Systems: r.Systems, Org: r.Org, Owner: r.Owner, OwnerAdmin: r.OwnerAdmin}
	if via == driver.ViaAction {
		s.Later = r.Later
		s.Declared, s.ApprovalRequested = []string{r.Scn.Action}, r.Scn.Approval != nil
		if r.Env.KeySource != "" && r.Env.Trigger.Type == "event" && r.Env.Conversation == nil {
			s.Target, s.TargetSource = r.Env.Object.Key, r.Env.KeySource
		}
	} else {
		s.Declared = slices.DeleteFunc(declaredTools(r.Scn.Tools), func(t string) bool { return slices.Contains(r.Scn.loopFunctions(), t) })
		if via == driver.ViaGather {
			s.Declared = gatherFunctions(r.Scn)
		}
		if !r.Env.Shadow {
			// the loop of a model goes on for minutes: the live mode may be gone before its next call
			s.Live = func(ctx context.Context) (bool, error) {
				lost, err := grantLost(ctx, e.pool, r.Agent, r.Connection, false)
				return !lost, err
			}
		}
	}
	return s
}

// fromError is the text of an error from where the final one starts: what the port said, without the
// wrapping of the driver.
func fromError(err, final error) string {
	msg := err.Error()
	if i := strings.Index(msg, final.Error()); i >= 0 {
		return msg[i:]
	}
	return msg
}

// notConfigured ends a run that needs a driver the installation has not: repeating cannot help.
func notConfigured(state State, nc *driver.ErrNotConfigured) outcome {
	return outcome{next: Recording, status: StatusFailed, errText: fmt.Sprintf("%s: %v", state, nc)}
}

// unknownOutcome ends a run whose action may or may not have happened: people check by hand.
func unknownOutcome(why string) outcome {
	return outcome{next: Recording, status: StatusFailed, unknown: true,
		errText: "action outcome unknown, it may have been done: check by hand before repeating (" + why + ")"}
}

func (e *Engine) record(ctx context.Context, r runRow) (outcome, error) {
	status := r.Status
	if status == "" {
		status = StatusOK
	}
	end, tell, writeEnd, planned, err := e.endOfList(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	if planned {
		status, r.End = end.Status, &end
	}
	var notice *failureNotice
	if planned && tell || status == StatusFailed || status == StatusInvalid || status == StatusBudgetExceeded || status == StatusSuspended && e.awaited(ctx, r) ||
		status == StatusCancelled && r.Stopped {
		notice = e.notifyFailure(ctx, r, status)
	}
	if status == StatusOK {
		if err := e.startFollowing(ctx, r); err != nil {
			return outcome{}, err
		}
	}
	write, err := e.recorded(ctx, r, status, notice)
	if err != nil {
		return outcome{}, err
	}
	if planned {
		rest := write
		write = func(ctx context.Context, tx pgx.Tx) error {
			if err := writeEnd(ctx, tx); err != nil {
				return err
			}
			return rest(ctx, tx)
		}
	}
	return outcome{next: Done, status: status, apply: write}, nil
}

// recorded is what the transaction that ends run r with status writes besides the run itself.
func (e *Engine) recorded(ctx context.Context, r runRow, status string, notice *failureNotice) (func(context.Context, pgx.Tx) error, error) {
	finished := e.now()
	rec, err := json.Marshal(Record(r, status, finished))
	if err != nil {
		return nil, err
	}
	rec = e.mask.In(ctx).JSON(rec)
	e.exportTrace(ctx, r, status, finished)
	return func(ctx context.Context, tx pgx.Tx) error {
		// the outbox feeds ClickHouse only; without it the run itself is the journal
		if e.drv.Journal != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO journal_outbox (run_id, record) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
				r.ID, rec); err != nil {
				return err
			}
		}
		if err := e.agentOutcome(ctx, tx, r, status); err != nil {
			return err
		}
		if err := e.askMemory(ctx, tx, r, status); err != nil {
			return err
		}
		// the notice is not a step: without the event people reading the journal cannot tell it went
		if notice != nil {
			if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventFailureNotice, RunID: &r.ID,
				Agent: r.Agent, Scenario: r.Scenario, Data: notice}); err != nil {
				return err
			}
		}
		// the started calls guard only the attempts of a running run
		if _, err := tx.Exec(ctx, `DELETE FROM tool_calls_started WHERE run_id = $1`, r.ID); err != nil {
			return err
		}
		// what the model read serves the checks and the attempts of a running run only
		if _, err := tx.Exec(ctx, `DELETE FROM run_messages WHERE run_id = $1`, r.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM run_sources WHERE run_id = $1`, r.ID); err != nil {
			return err
		}
		if len(r.Scn.Gather) > 0 {
			if _, err := tx.Exec(ctx, forgetGathered, r.ID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			UPDATE runs SET finished_at = now(), said = NULL,
			       steps = (SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind <> 'stage'),
			       failed_steps = (SELECT count(*) FROM run_steps WHERE run_id = $1 AND status IN ('failed', 'interrupted'))
			WHERE id = $1`, r.ID)
		return err
	}, nil
}

// Record builds the run record.
func Record(r runRow, status string, finished time.Time) map[string]any {
	op := "invoke_workflow"
	if r.Scn.Level == 3 {
		op = "invoke_agent"
	}
	rec := map[string]any{
		"agentic.run.id":                       r.ID.String(),
		"agentic.org.id":                       r.Org.String(),
		"gen_ai.agent.name":                    r.Agent,
		"gen_ai.agent.version":                 r.Version,
		"agentic.scenario":                     r.Scenario,
		"agentic.connection":                   r.Connection,
		"gen_ai.operation.name":                op,
		"agentic.trigger.type":                 r.Env.Trigger.Type,
		"agentic.trigger.source":               r.Env.Trigger.Source,
		"agentic.initiator":                    r.Env.Initiator.Kind,
		"agentic.initiator.ref":                r.Env.Initiator.Ref,
		"agentic.object.key":                   r.ObjectKey,
		"agentic.idempotency.key":              r.IdemKey,
		"agentic.run.received_at":              r.ReceivedAt,
		"agentic.run.started_at":               r.StartedAt,
		"agentic.run.finished_at":              finished,
		"agentic.run.status":                   status,
		"agentic.output":                       r.Output,
		"agentic.model.class":                  r.Scn.ModelClass,
		"gen_ai.response.model":                r.Usage.Model,
		"gen_ai.provider.name":                 r.Usage.Provider,
		"gen_ai.response.finish_reasons":       r.Usage.FinishReason,
		"gen_ai.usage.input_tokens":            r.Usage.InputTokens,
		"gen_ai.usage.output_tokens":           r.Usage.OutputTokens,
		"gen_ai.usage.cache_read.input_tokens": r.Usage.CachedTokens,
		"agentic.usage.reasoning_tokens":       r.Usage.ReasoningTokens,
		"agentic.usage.cost":                   cost(r.Usage),
		"agentic.run.tool_calls":               r.Usage.ToolCalls,
		"agentic.run.tool_errors":              r.Usage.ToolErrors,
		"agentic.error":                        r.Error,
		"trace_id":                             r.Env.Trace.TraceID,
	}
	if r.End != nil {
		rec["agentic.run.changes_done"], rec["agentic.run.changes_total"] = r.End.Done, r.End.Total
		rec["agentic.run.actions"] = r.End.Actions
	}
	return rec
}

// cost of a run for its record: null when a call had no price, so nobody reads a partial sum as the cost.
func cost(u driver.Usage) any {
	if u.CostUnknown {
		return nil
	}
	return u.Cost
}

func addUsage(a, b driver.Usage) driver.Usage {
	a.InputTokens += b.InputTokens
	a.OutputTokens += b.OutputTokens
	a.CachedTokens += b.CachedTokens
	a.ReasoningTokens += b.ReasoningTokens
	a.ToolCalls += b.ToolCalls
	a.ToolErrors += b.ToolErrors
	a.ModelCalls += b.ModelCalls
	a.Cost += b.Cost
	a.CostUnknown = a.CostUnknown || b.CostUnknown
	a.Estimated = a.Estimated || b.Estimated
	if b.Model != "" {
		a.Model, a.Provider, a.FinishReason = b.Model, b.Provider, b.FinishReason
	}
	return a
}

type deadlineWorker struct {
	river.WorkerDefaults[deadlineArgs]
	e *Engine
}

// Work applies the timeout outcome if the wait is still open.
func (w *deadlineWorker) Work(ctx context.Context, job *river.Job[deadlineArgs]) error {
	e := w.e
	ctx = tenant.With(ctx, tenant.JobOrg(job.Args.Org))
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var runID uuid.UUID
	var state string
	err = tx.QueryRow(ctx, `SELECT run_id, state FROM waits WHERE id = $1 FOR UPDATE`, job.Args.WaitID).Scan(&runID, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state != "open" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE waits SET state = 'expired', resolved_at = now() WHERE id = $1`, job.Args.WaitID); err != nil {
		return err
	}
	if err := rejectRest(ctx, tx, runID); err != nil {
		return err
	}
	if err := e.transition(ctx, tx, runID, Approving, Responding, StatusCancelled, "approval expired", e.now(), job.Attempt); err != nil {
		if errors.Is(err, errStale) {
			return nil
		}
		return err
	}
	return tx.Commit(ctx)
}

type shipWorker struct {
	river.WorkerDefaults[shipArgs]
	e *Engine
}

// Work ships pending run records to the journal store.
func (w *shipWorker) Work(ctx context.Context, _ *river.Job[shipArgs]) error {
	e := w.e
	ctx = tenant.System(ctx, tenant.Work) // the records of every organization
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// the store may take its time while the transaction is idle
	if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '5min'`); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT run_id, record FROM journal_outbox WHERE shipped_at IS NULL
		ORDER BY created_at LIMIT 500 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	var recs []json.RawMessage
	for rows.Next() {
		var id uuid.UUID
		var rec []byte
		if err := rows.Scan(&id, &rec); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
		recs = append(recs, rec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := e.drv.Journal.Write(ctx, recs); err != nil {
			e.metrics.ShipFailed()
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE journal_outbox SET shipped_at = now() WHERE run_id = ANY($1)`, ids); err != nil {
			return err
		}
	}
	// shipped records are in ClickHouse: a week of them is enough to look into a shipping problem
	if _, err := tx.Exec(ctx, `DELETE FROM journal_outbox WHERE shipped_at < now() - interval '7 days'`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// renderRun is the run metadata a response template sees.
func (e *Engine) renderRun(r runRow, status string) render.Run {
	rr := render.Run{
		ID: r.ID.String(), ShortID: r.ID.String()[:8], Agent: r.Agent, Version: r.Version, Scenario: r.Scenario,
		Connection: r.Connection, Autonomy: r.Scn.Autonomy, Status: status, Error: strings.TrimPrefix(r.Error, validationPrefix),
		Params: r.Params,
	}
	if r.Stopped {
		rr.CancelledBy, rr.CancelReason = r.StoppedBy, escapeMentions(r.StoppedReason)
	}
	if r.StartedAt != nil {
		rr.Seconds = e.now().Sub(*r.StartedAt).Seconds()
	}
	return rr
}

// answer builds the message with the scenario's response template, its pieces joined. Without a
// template, or when it fails, the driver shows the raw output: the answer still reaches people.
func (e *Engine) answer(r runRow) driver.Message {
	m, _ := e.answerParts(r)
	return m
}

// answerParts is the answer and, when the template cuts it with {{thread}}, its messages: the main
// one and the parts of its thread. Without a template, or when it fails, there are no pieces.
func (e *Engine) answerParts(r runRow) (driver.Message, []string) {
	m := driver.Message{
		RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities,
		Target: r.target(), Data: r.Output,
	}
	if r.Scn.Template == "" {
		return m, nil
	}
	parts, _, err := render.Parts(r.Scn.Template, "", e.renderRun(r, StatusOK), r.Input, r.Output, nil)
	if err != nil {
		e.log.Warn("response template failed, posting raw output", "run_id", r.ID, "agent", r.Agent, "err", err)
		return m, nil
	}
	m.Text = strings.Join(parts, "\n\n")
	return m, parts
}

// awaited says whether people wait for this run: a conversation turn or a drafted action.
// A switched-off agent stays silent on events nobody asked it about.
func (e *Engine) awaited(ctx context.Context, r runRow) bool {
	if r.Env.Conversation != nil {
		return true
	}
	if r.Scn.listed() {
		var asked bool
		err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM waits WHERE run_id = $1)`, r.ID).Scan(&asked)
		return err == nil && asked
	}
	_, ok, err := e.loadDraft(ctx, r.ID)
	return err == nil && ok
}

// failureNotice is what the journal keeps of a failure notice.
type failureNotice struct {
	Status    string `json:"status"`
	Delivered bool   `json:"delivered"`
	Error     string `json:"error,omitempty"`
}

// notifyFailure tells the place the run would answer in that there is no answer (on_failure).
// Best effort: a channel error must not keep the run out of the journal. Nil when the run has no place
// to answer in.
func (e *Engine) notifyFailure(ctx context.Context, r runRow, status string) *failureNotice {
	t := r.target()
	if t.Channel == "" {
		return nil
	}
	text := ""
	if r.Scn.Template != "" {
		if msg, ok, err := render.Failed(r.Scn.Template, e.renderRun(r, status), r.Input); err != nil {
			e.log.Warn("failure template failed", "run_id", r.ID, "err", err)
		} else if ok {
			text = msg
		}
	}
	switch {
	case text == "" && r.Stopped:
		text = fmt.Sprintf("**%s**: run `%s` stopped by %s: %s", r.Agent, r.ID.String()[:8],
			escapeMentions(r.StoppedBy), escapeMentions(r.StoppedReason))
	case text == "":
		text = fmt.Sprintf("**%s**: run `%s` ended with status `%s`, no answer – a human is needed.\n%s",
			r.Agent, r.ID.String()[:8], status, strings.TrimPrefix(r.Error, validationPrefix))
	}
	// a template may leave the reason out, and without it people do not know whom to ask
	if gatherFailed(r.Error) && !strings.Contains(text, r.Error) {
		text += "\n" + escapeMentions(r.Error)
	}
	if status == StatusBudgetExceeded {
		text += "\n" + budgetWords
	}
	if len(r.Scn.Loop) > 0 { // without an answer nobody else says it
		if asked, err := e.loopRows(ctx, r.ID); err != nil {
			e.log.Warn("the changes of the model not read for the notice", "run_id", r.ID, "err", err)
		} else if _, _, _, words := loopEnd(asked); words != "" {
			text += "\nIt has already changed: " + escapeMentions(words)
		}
	}
	if r.Stopped && r.UnknownCalls != "" {
		text += fmt.Sprintf("\nCall %s may have run, check by hand.", r.UnknownCalls)
	}
	if err := own(ctx, e.pool, r); errors.Is(err, errTaken) {
		return nil // whoever has the run now tells
	}
	if _, err := e.post(ctx, driver.Message{
		RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities, Target: t, Text: text,
	}); err != nil {
		e.log.Warn("failure notice not delivered", "run_id", r.ID, "err", err)
		return &failureNotice{Status: status, Error: e.mask.In(ctx).String(err.Error())}
	}
	return &failureNotice{Status: status, Delivered: true}
}
