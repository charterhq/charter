package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/render"
)

// A run whose scenario holds a list of changes: the plan is written once the output is checked, then every entry into
// executing sends one step, and one question asks about the rest. What goes next is said by Next (changeplan.go); here
// is only the carrying out. A step on its own is a run with a scenario of one action, so the rights, the mark before a
// change and what follows from it are the ones every action has.

// notSentTries is how many times a change that did not leave is tried while other steps wait behind it.
const notSentTries = 3

// ErrStepsChanged: the ticked steps are not what the card would show for them now.
var ErrStepsChanged = driver.ErrStepsChanged

// listed says whether the scenario holds a list of changes; a version stored before there was one goes the way of a
// single action.
func (s Scenario) listed() bool { return s.Autonomy == "act" && len(s.Actions) > 0 }

// step finds a step of the list.
func (s Scenario) step(id string) ActionStep {
	for _, a := range s.Changes() {
		if a.ID == id {
			return a
		}
	}
	return ActionStep{ID: id, Title: id}
}

func (a ActionStep) name() string {
	if a.Title != "" {
		return a.Title
	}
	return a.ID
}

// only is the run as if the step were its single action; draft is the row of the step, uuid.Nil before there is one.
func (r runRow) only(a ActionStep, draft uuid.UUID) runRow {
	r.Scn.Action, r.Scn.ActionInput, r.Scn.ActionRender, r.Scn.ActionOutcome = a.Function, a.Input, a.Render, a.Outcome
	r.Scn.Approval = nil
	if a.Ask {
		if r.Scn.Approval = r.Scn.Question; r.Scn.Approval == nil {
			r.Scn.Approval = &Approval{}
		}
	}
	r.Draft, r.Step = draft, &a
	return r
}

// makePlan decides every step from the output: what is left out, what may not go, what a person has to look at.
func (e *Engine) makePlan(ctx context.Context, r runRow) ([]changeRow, error) {
	var rows []changeRow
	for _, a := range r.Scn.Actions {
		c := changeRow{PlanStep: PlanStep{ID: a.ID, Important: a.Important, Needs: a.Needs, Ask: a.Ask, State: StepPlanned},
			Draft: changeID(r.ID, a.ID), Function: a.Function}
		if err := e.planStep(ctx, r.only(a, uuid.Nil), &c); err != nil {
			return nil, err
		}
		rows = append(rows, c)
	}
	return rows, nil
}

func (e *Engine) planStep(ctx context.Context, r runRow, c *changeRow) error {
	refuse := func(why string) error {
		c.State, c.Reason, c.Detail = StepRefused, "", e.mask.In(ctx).String(why)
		return nil
	}
	args, ok, err := e.actionArgs(r)
	switch {
	case err != nil:
		return refuse(err.Error())
	case !ok:
		c.State, c.Reason = StepSkipped, WhyCondition
		return nil
	}
	c.Action = e.mask.In(ctx).JSON(args)
	c.Refs = r.laterIn(args)
	r.Later = c.Refs
	if c.Fingerprint, err = Fingerprint(args); err != nil {
		return refuse(err.Error())
	}
	if r.Env.Shadow {
		acts, err := e.actsInShadow(ctx, r)
		if err != nil {
			return err
		}
		if !acts {
			c.State, c.Reason = StepNotRun, WhyShadow
			return nil
		}
	}
	if out, stop, err := e.checkAction(ctx, r); err != nil {
		return err
	} else if stop {
		return refuse(out.errText)
	}
	need, out, stop, err := e.needOf(ctx, r, args)
	if err != nil {
		return err
	}
	if stop {
		return refuse(out.errText)
	}
	if need == nil && len(c.Refs) > 0 {
		return refuse(c.Function + " does not go by a connection of the owner: it takes no value of a step before it")
	}
	if need != nil {
		c.Access, c.Bound = need.access(), json.RawMessage(need.bound())
		c.Ask = c.Ask || need.Person
	}
	if c.Ask && r.Env.Shadow {
		c.State, c.Reason = StepNotRun, WhyShadow // nobody is asked in shadow
	}
	return nil
}

// checkList plans the changes of a run. Whether people can be asked at all is looked at here: with the first steps done
// it would be too late.
func (e *Engine) checkList(ctx context.Context, r runRow) (outcome, error) {
	if nc, off := driver.NotConfigured("tools", e.drv.Tools); off {
		return notConfigured(r.State, nc), nil
	}
	rows, err := e.makePlan(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	if slices.ContainsFunc(rows, func(c changeRow) bool { return c.Ask && c.open() }) {
		if out, no, err := e.cannotAsk(ctx, r, rows); err != nil || no {
			return out, err
		}
	}
	return e.goOnList(r, rows, planOf(rows), func(ctx context.Context, tx pgx.Tx) error {
		return writePlan(ctx, tx, r.ID, r.Env.Initiator.ID, rows)
	}), nil
}

// cannotAsk says why nobody could answer a question about the open steps.
func (e *Engine) cannotAsk(ctx context.Context, r runRow, rows []changeRow) (outcome, bool, error) {
	if d, err := e.waitAllowed(ctx, r); err != nil {
		return outcome{}, false, err
	} else if d != nil {
		return outcome{next: Recording, status: StatusSuspended, errText: d.Error()}, true, nil
	}
	owner := slices.ContainsFunc(rows, func(c changeRow) bool { return c.open() && c.Access != nil })
	if !r.quiet() && !owner {
		// people answer in a chat; the owner of a key does it in the UI
		m := driver.Message{Identities: r.Identities, Target: r.target()}
		var nc *driver.ErrNotConfigured
		if _, err := e.channelFor(&m); errors.As(err, &nc) {
			return notConfigured(r.State, nc), true, nil
		}
	}
	return outcome{}, false, nil
}

// planNow is the plan of the run at the start of its step. A core of an earlier release may have brought the run here
// without one.
func (e *Engine) planNow(ctx context.Context, r runRow) ([]changeRow, error) {
	rows, err := readPlan(ctx, e.pool, r.ID, r.Scn, true)
	if err != nil || len(rows) > 0 {
		return rows, err
	}
	if rows, err = e.makePlan(ctx, r); err != nil {
		return nil, err
	}
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if err := own(ctx, tx, r); err != nil {
			return err
		}
		return writePlan(ctx, tx, r.ID, r.Env.Initiator.ID, rows)
	}); err != nil {
		return nil, err
	}
	return readPlan(ctx, e.pool, r.ID, r.Scn, true)
}

// goOnList is where the run goes after its steps have come to now. before is what the transaction writes first.
func (e *Engine) goOnList(r runRow, rows []changeRow, now []PlanStep, before func(context.Context, pgx.Tx) error) outcome {
	next, status, errText := afterPlan(r.Scn, now)
	return outcome{next: next, status: status, errText: errText, apply: func(ctx context.Context, tx pgx.Tx) error {
		if before != nil {
			if err := before(ctx, tx); err != nil {
				return err
			}
		}
		return savePlan(ctx, tx, rows, now)
	}}
}

// afterPlan settles the steps and says which state comes next. The steps of a question that is not open yet stay
// planned: they wait once there is something to answer.
func afterPlan(scn Scenario, now []PlanStep) (next State, status, errText string) {
	switch move, _ := Next(now, false); move {
	case MoveSend:
		return Executing, "", ""
	case MoveAsk:
		for i := range now {
			if now[i].State == StepWaiting {
				now[i].State = StepPlanned
			}
		}
		return Approving, "", ""
	case MoveWait:
		return Approving, "", ""
	}
	end := EndOf(now, NotStopped)
	next = Responding
	if end.Silent {
		next = Recording
	}
	if end.Status != StatusOK {
		status, errText = end.Status, strings.Join(missing(scn, now), "; ")
	}
	return next, status, errText
}

// missing says of every step that was to be done and is not what became of it, a line each.
func missing(scn Scenario, steps []PlanStep) []string {
	var out []string
	for _, s := range steps {
		if s.missed() {
			out = append(out, scn.step(s.ID).name()+": "+s.words(scn))
		}
	}
	return out
}

// words is why a step was not done.
func (s PlanStep) words(scn Scenario) string {
	about := func(what string) string { return fmt.Sprintf(what, scn.step(s.Detail).name()) }
	switch s.State {
	case StepRefused:
		if s.Detail != "" {
			return s.Detail
		}
		return "not done"
	case StepUnknown:
		return "the outcome is unknown, it may have been done: check by hand before repeating"
	case StepRejected:
		return "not agreed to"
	case StepDeclined:
		switch s.Reason {
		case WhyNeeds:
			return about("left out with %q")
		case WhyImportant:
			return about("left out with %q, an important step")
		}
		return "left out by a person"
	case StepSkipped:
		if s.Reason == WhyValue {
			return about("not done: the answer of %q has no value for it")
		}
		if s.Reason == WhyNeeds {
			return about("not done, for %q is not")
		}
		return "not needed this time"
	case StepNotRun:
		switch s.Reason {
		case WhyImportant:
			return about("not done, for %q is not, and it is important")
		case WhyShadow:
			return "not done in shadow"
		}
		return "not done, the run ended before it"
	}
	return string(s.State)
}

// stoppedList ends a run a person stopped between two changes; the record says of the steps left that they were not made.
func stoppedList(r runRow) outcome {
	return outcome{next: Recording, status: StatusCancelled, errText: fmt.Sprintf("cancelled by %s: %s", r.StoppedBy, r.StoppedReason)}
}

// executeList sends the next step of the plan and nothing more: between two steps the run may go to another core.
func (e *Engine) executeList(ctx context.Context, r runRow, w *stepWriter) (outcome, error) {
	if r.Stopped {
		return stoppedList(r), nil
	}
	rows, err := e.planNow(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	now := planOf(rows)
	move, i := Next(now, false)
	if move != MoveSend {
		return e.goOnList(r, rows, planOf(rows), nil), nil
	}
	if len(rows[i].Refs) > 0 {
		args, _, lost, err := e.fillStep(ctx, r, rows, i)
		if err != nil {
			return outcome{}, err
		}
		if lost != nil {
			now[i].State, now[i].Reason, now[i].Detail = StepSkipped, WhyValue, lost.Step
			return e.goOnList(r, rows, now, nil), nil
		}
		// what people agreed to stays beside what goes; the same values come out on every attempt
		if _, err := e.pool.Exec(ctx, `UPDATE drafts SET sent = $2 WHERE id = $1 AND called_at IS NULL`, rows[i].Draft, []byte(args)); err != nil {
			return outcome{}, err
		}
	}
	var out outcome
	var midway int
	if len(r.Scn.Loop) > 0 {
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM drafts WHERE run_id = $1 AND step LIKE '`+loopStep+`%' AND called_at IS NOT NULL`, r.ID).Scan(&midway); err != nil {
			return outcome{}, err
		}
	}
	if sent := countCalled(rows) + midway; sent >= e.maxChanges {
		out = outcome{status: StatusFailed, errText: fmt.Sprintf("a run makes at most %d changes in this installation", e.maxChanges)}
	} else {
		out, err = e.execute(ctx, r.only(r.Scn.step(now[i].ID), rows[i].Draft), w)
	}
	if errors.Is(err, errRunStopped) {
		return outcome{}, err // the next attempt reads who stopped it
	}
	if err != nil {
		var snooze *river.JobSnoozeError
		if errors.Is(err, errTaken) || driver.HandingOver(ctx) || errors.As(err, &snooze) || !e.gaveUp(r, err, now[i+1:]) {
			return outcome{}, err
		}
		// what was marked and not taken back may have gone
		var called bool
		if qerr := e.pool.QueryRow(ctx, `SELECT called_at IS NOT NULL FROM drafts WHERE id = $1`, rows[i].Draft).Scan(&called); qerr != nil {
			return outcome{}, err
		}
		out = outcome{next: Recording, status: StatusFailed, errText: err.Error()}
		if called {
			out = unknownOutcome(err.Error())
		}
	}
	if out.status == StatusFailed && !out.unknown {
		// refused, for the agent was stopped at that very moment: then its turn did not come
		if off, held, err := e.suspended(ctx, r, " before the action", true); err != nil || held {
			return off, err
		}
		if stopped, err := stoppedNow(ctx, e.pool, r.ID); err != nil {
			return outcome{}, err
		} else if stopped && strings.Contains(out.errText, errRunStopped.Error()) {
			return outcome{}, errRunStopped
		}
	}
	switch {
	case out.status == StatusSuspended:
		return out, nil // the agent was stopped: the record says of every step that its turn did not come
	case out.status == "":
		now[i].State = StepDone
	case out.unknown:
		now[i].State = StepUnknown
	default:
		now[i].State, now[i].Detail = StepRefused, e.mask.In(ctx).String(strings.TrimPrefix(out.errText, "not done: "))
	}
	return e.goOnList(r, rows, now, out.apply), nil
}

func countCalled(rows []changeRow) (n int) {
	for _, c := range rows {
		if c.Called {
			n++
		}
	}
	return n
}

// gaveUp says whether a step that could not be sent is tried no more: while others wait behind it the core does not
// keep them for long. A database that is away is not the fault of the step.
func (e *Engine) gaveUp(r runRow, err error, behind []PlanStep) bool {
	if r.JobAttempt >= stepMaxAttempts {
		return true
	}
	return r.JobAttempt >= notSentTries && errors.Is(err, driver.ErrNotSent) && !outage.Down(err) && slices.ContainsFunc(behind, PlanStep.open)
}

// approveList asks one question about the rest of the plan.
func (e *Engine) approveList(ctx context.Context, r runRow) (outcome, error) {
	if r.Stopped {
		return stoppedList(r), nil
	}
	if out, off, err := e.suspended(ctx, r, " before approval", true); err != nil || off {
		return out, err
	}
	var wait, draft uuid.UUID
	var fp string
	var deadline time.Time
	var told bool
	err := e.pool.QueryRow(ctx, `SELECT id, draft_id, coalesce(fingerprint, ''), deadline, asked_at IS NOT NULL FROM waits WHERE run_id = $1 AND state = 'open'`, r.ID).
		Scan(&wait, &draft, &fp, &deadline, &told)
	if told {
		return outcome{stay: true}, nil // an earlier attempt asked and was lost after it
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return outcome{}, err
	}
	rows, perr := e.planNow(ctx, r)
	if perr != nil {
		return outcome{}, perr
	}
	if errors.Is(err, pgx.ErrNoRows) {
		now := planOf(rows)
		if move, _ := Next(now, false); move != MoveAsk {
			return e.goOnList(r, rows, planOf(rows), nil), nil
		}
		if out, no, err := e.cannotAsk(ctx, r, rows); err != nil {
			return outcome{}, err
		} else if no {
			// some steps may be done already: the ones nobody can be asked about are not, and the run ends by its count
			for i := range now {
				if now[i].State == StepWaiting {
					now[i].State, now[i].Detail = StepRefused, out.errText
				}
			}
			return e.goOnList(r, rows, now, nil), nil
		}
		if err := e.fillAsked(ctx, r, rows, now); err != nil {
			return outcome{}, err
		}
		if move, _ := Next(now, false); move != MoveWait {
			return e.goOnList(r, rows, now, nil), nil // a value came unfit, and nothing is left to ask about
		}
		e.readNames(ctx, r, rows, now)
		if wait, draft, fp, deadline, err = e.openQuestion(ctx, r, rows, now); err != nil {
			return outcome{}, err
		}
	}
	if err := own(ctx, e.pool, r); err != nil {
		return outcome{}, err
	}
	if told, err := e.tellOwner(ctx, r, draft); err != nil {
		return outcome{}, err
	} else if told || r.quiet() {
		return e.asked(ctx, wait), nil
	}
	action, err := e.restAction(ctx, r.Scn, wait)
	if err != nil {
		return outcome{}, err
	}
	steps, err := e.askedSteps(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	if _, err := e.askApproval(ctx, driver.ApprovalRequest{
		Message: driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities,
			Target: r.target(), Text: e.answer(r).Text},
		WaitID: wait.String(), DraftID: draft.String(), Fingerprint: fp, Action: action, Deadline: deadline, Steps: steps, Link: e.runLink(r.ID),
	}); err != nil {
		return outcome{}, err
	}
	return e.asked(ctx, wait), nil
}

// namesTimeout is how long a question waits for the names of its values: people see the numbers of the rest.
const namesTimeout = 10 * time.Second

// readNames reads the names of what the waiting steps would show as numbers, before the question and outside of its
// transaction.
func (e *Engine) readNames(ctx context.Context, r runRow, rows []changeRow, now []PlanStep) {
	p, ok := e.drv.Tools.(interface {
		Shown(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) map[string]string
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, namesTimeout)
	defer cancel()
	places := make(chan struct{}, 4) // a system is not asked of fifty steps at once
	var wg sync.WaitGroup
	for i, s := range now {
		if s.State != StepWaiting || rows[i].Access == nil {
			continue
		}
		places <- struct{}{}
		wg.Go(func() {
			defer func() { <-places }()
			rows[i].Shown = p.Shown(ctx, e.toolScope(r.only(r.Scn.step(s.ID), rows[i].Draft), driver.ViaAction), rows[i].Function, rows[i].Action)
		})
	}
	wg.Wait()
}

// openQuestion writes the question about the waiting steps of now.
func (e *Engine) openQuestion(ctx context.Context, r runRow, rows []changeRow, now []PlanStep) (wait, draft uuid.UUID, fp string, deadline time.Time, err error) {
	var rest []changeRow
	for i, s := range now {
		if s.State == StepWaiting {
			rest = append(rest, rows[i])
		}
	}
	// whoever reads a question by its draft learns from it who may answer: one that goes by the key of the owner says it
	// for all of them
	draft = rest[0].Draft
	if i := slices.IndexFunc(rest, func(c changeRow) bool { return c.Access != nil }); i >= 0 {
		draft = rest[i].Draft
	}
	if fp, err = restFingerprint(rest); err != nil {
		return
	}
	var set Approval
	if q := r.Scn.Asking(); q != nil {
		set = *q
	}
	if set.Timeout == 0 {
		set.Timeout = Duration(defaultApprovalTimeout)
	}
	if set.OnTimeout == "" {
		set.OnTimeout = "cancel"
	}
	wait, deadline = uuid.New(), e.now().Add(time.Duration(set.Timeout))
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		// people may have answered another core meanwhile: a second wait would stay for ever
		if err := own(ctx, tx, r); err != nil {
			return err
		}
		if stopped, err := stoppedNow(ctx, tx, r.ID); err != nil {
			return err
		} else if stopped {
			return errRunStopped // it came with the last change before the question
		}
		if err := savePlan(ctx, tx, rows, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state, fingerprint) VALUES ($1, $2, 'approval', $3, $4, $5, 'open', $6)`,
			wait, r.ID, draft, deadline, set.OnTimeout, fp); err != nil {
			return err
		}
		if err := keepFilled(ctx, tx, rows); err != nil {
			return err
		}
		for _, c := range rest {
			if c.Shown == nil {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE drafts SET shown = $2 WHERE id = $1`, c.Draft, c.Shown); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE drafts SET wait_id = $2 WHERE run_id = $1 AND state = 'waiting'`, r.ID, wait); err != nil {
			return err
		}
		if r.Env.Conversation != nil {
			// the draft is the agent's turn: the next message is read against it
			if err := saveAgentMessage(ctx, tx, r, answerText(e.answer(r).Text, r.Output)); err != nil {
				return err
			}
		}
		if err := e.emitWait(ctx, tx, r, wait); err != nil {
			return err
		}
		if _, err := e.client.InsertTx(ctx, tx, deadlineArgs{WaitID: wait.String(), Org: r.Org}, &river.InsertOpts{ScheduledAt: deadline}); err != nil {
			return err
		}
		if !r.Env.Talk {
			return nil
		}
		to, _ := streamOf(r.Env)
		_, err := to.append(ctx, tx, "wait.opened", WaitView{ID: wait.String(), RunID: r.ID.String(), Action: json.RawMessage(`null`), Fingerprint: fp, Deadline: deadline,
			Initiator: r.Env.Initiator.ID, Distinct: set.DistinctApprover, Steps: stepViews(r.Scn, rows, now)})
		return err
	})
	return
}

// restFingerprint is what a person agrees to: the steps of the question in their order, how they hang together, and what
// was decided about each.
func restFingerprint(rest []changeRow) (string, error) {
	type part struct {
		ID, Function, Fingerprint string
		Important                 bool
		Needs                     []string
		Bound                     any
	}
	parts := make([]part, len(rest))
	for i, c := range rest {
		parts[i] = part{c.ID, c.Function, c.Fingerprint, c.Important, c.Needs, c.Bound}
	}
	b, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	return Fingerprint(b)
}

// StepView is a step of a plan as people see it.
type StepView struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Function string          `json:"function"`
	Args     json.RawMessage `json:"args"`
	// Later are the values Args lack yet: a mark stands in their place.
	Later []driver.LaterValue `json:"later,omitempty"`
	// Shown are the names of values that say nothing by themselves, by argument.
	Shown     map[string]string `json:"shown,omitempty"`
	Important bool              `json:"important"`
	Needs     []string          `json:"needs,omitempty"`
	State     StepState         `json:"state"`
	Reason    string            `json:"reason,omitempty"`
	Detail    string            `json:"detail,omitempty"`
	// Change is what a change by the connection of the owner does.
	Change any `json:"change,omitempty"`
}

func stepViews(scn Scenario, rows []changeRow, now []PlanStep) []StepView {
	out := make([]StepView, len(rows))
	for i, c := range rows {
		s := now[i]
		args := c.Action
		if len(args) == 0 {
			args = json.RawMessage(`null`)
		}
		out[i] = StepView{ID: s.ID, Title: scn.step(s.ID).name(), Function: c.Function, Args: args, Later: c.Refs, Shown: c.Shown, Important: s.Important, Needs: s.Needs,
			State: s.State, Reason: s.Reason, Detail: s.Detail, Change: c.Bound}
	}
	return out
}

// restAction is the question as a channel shows it: every waiting step with exactly what it would send.
func (e *Engine) restAction(ctx context.Context, scn Scenario, wait uuid.UUID) (json.RawMessage, error) {
	rows, err := e.pool.Query(ctx, `SELECT step, function, action, refs FROM drafts WHERE wait_id = $1 AND state = 'waiting' ORDER BY idx`, wait)
	if err != nil {
		return nil, err
	}
	type part struct {
		Title    string          `json:"title"`
		Function string          `json:"function"`
		Args     json.RawMessage `json:"args"`
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p part, err error) {
		var refs []driver.LaterValue
		err = row.Scan(&p.Title, &p.Function, &p.Args, &refs)
		p.Args = markWords(scn, p.Args, refs)
		p.Title = scn.step(p.Title).name()
		return p, err
	})
	if err != nil {
		return nil, err
	}
	if len(scn.Actions) == 1 && len(parts) == 1 {
		return parts[0].Args, nil // one action is asked about as it always was
	}
	return json.Marshal(parts)
}

// restTitle names the waiting steps in one line.
func (e *Engine) restTitle(ctx context.Context, scn Scenario, runID uuid.UUID) (string, error) {
	rows, err := e.pool.Query(ctx, `SELECT step FROM drafts WHERE run_id = $1 AND state = 'waiting' ORDER BY idx`, runID)
	if err != nil {
		return "", err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for i, id := range ids {
		ids[i] = plain(scn.step(id).name())
	}
	return strings.Join(ids, ", "), err
}

// answerRest writes a yes to the ticked steps of a question, nil – to all of them, in the transaction that closes it.
func answerRest(ctx context.Context, tx pgx.Tx, runID uuid.UUID, ticked []string, by, kind string, account *uuid.UUID, platform bool) error {
	rows, err := readPlan(ctx, tx, runID, Scenario{}, false)
	if err != nil {
		return err
	}
	steps := planOf(rows)
	if ticked == nil {
		for _, s := range steps {
			if s.State == StepWaiting {
				ticked = append(ticked, s.ID)
			}
		}
	}
	now, ok := Agree(steps, ticked)
	if !ok {
		return ErrStepsChanged
	}
	if err := savePlan(ctx, tx, rows, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE drafts SET approved_by = $3, approved_kind = $4, approved_account = $5, approved_platform = $6 WHERE run_id = $1 AND step = ANY($2)`,
		runID, ticked, by, kind, account, platform)
	return err
}

// rejectRest says no to every waiting step of a run; a run without a plan has none.
func rejectRest(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	rows, err := tx.Query(ctx, `UPDATE drafts SET state = $2, reason = '', detail = '' WHERE run_id = $1 AND state = 'waiting' RETURNING id`, runID, string(StepRejected))
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	return stepsEnded(ctx, tx, ids)
}

// auditAnswer writes who answered a question and what they said of each step.
func auditAnswer(ctx context.Context, tx pgx.Tx, who audit.Actor, waitID string, runID uuid.UUID, answer string) error {
	var agreed, left []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(step ORDER BY idx) FILTER (WHERE state = 'planned'), '{}'), coalesce(array_agg(step ORDER BY idx) FILTER (WHERE state <> 'planned'), '{}')
		FROM drafts WHERE wait_id = $1`, waitID).Scan(&agreed, &left); err != nil {
		return err
	}
	return writeAudit(ctx, tx, who, audit.WaitAnswer, waitID, map[string]any{"run": runID.String(), "answer": answer, "steps": agreed, "declined": left})
}

// askedSteps are the steps of the plan as a channel gets them; none of a scenario with one action.
func (e *Engine) askedSteps(ctx context.Context, r runRow) ([]driver.ApprovalStep, error) {
	if len(r.Scn.Actions) == 1 {
		return nil, nil
	}
	rows, err := readPlan(ctx, e.pool, r.ID, r.Scn, false)
	return approvalSteps(r.Scn, stepViews(r.Scn, rows, planOf(rows))), err
}

func approvalSteps(scn Scenario, views []StepView) []driver.ApprovalStep {
	out := make([]driver.ApprovalStep, len(views))
	for i, v := range views {
		out[i] = driver.ApprovalStep{ID: v.ID, Title: v.Title, Args: v.Args, Later: laterText(scn, v.Later), Shown: v.Shown, State: string(v.State), Important: v.Important}
		if v.State != StepWaiting && v.State != StepDone {
			out[i].Why = PlanStep{ID: v.ID, State: v.State, Reason: v.Reason, Detail: v.Detail}.words(scn)
		}
	}
	return out
}

// runLink is the run in the interface.
func (e *Engine) runLink(id uuid.UUID) string {
	if e.publicURL == "" {
		return ""
	}
	return strings.TrimSuffix(e.publicURL, "/") + "/ui/?view=journal&run=" + id.String()
}

// Preview implements driver.Approvals.
func (e *Engine) Preview(ctx context.Context, waitID string, steps []string) ([]driver.ApprovalStep, error) {
	scn, views, err := e.previewAnswer(ctx, waitID, steps)
	return approvalSteps(scn, views), err
}

// ResolveSteps implements driver.Approvals: a yes from a chat to some of the changes of a question.
func (e *Engine) ResolveSteps(ctx context.Context, waitID string, by driver.Person, fingerprint string, steps []string) error {
	return e.pressed(ctx, waitID, by, fingerprint, true, append([]string{}, steps...))
}

// PreviewAnswer says what becomes of every step of an open question when only the ticked ones are agreed to.
func (e *Engine) PreviewAnswer(ctx context.Context, waitID string, ticked []string) ([]StepView, error) {
	_, views, err := e.previewAnswer(ctx, waitID, ticked)
	return views, err
}

func (e *Engine) previewAnswer(ctx context.Context, waitID string, ticked []string) (Scenario, []StepView, error) {
	var scn Scenario
	ctx, err := e.inWaitOrg(ctx, waitID)
	if err != nil {
		return scn, nil, err
	}
	var runID uuid.UUID
	var raw []byte
	err = e.pool.QueryRow(ctx, `SELECT w.run_id, v.package -> 'scenarios' -> r.scenario FROM waits w JOIN runs r ON r.id = w.run_id JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE w.id = $1 AND w.state = 'open' AND w.fingerprint IS NOT NULL`, waitID).Scan(&runID, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return scn, nil, ErrWaitClosed
	}
	if err != nil {
		return scn, nil, err
	}
	if err := json.Unmarshal(raw, &scn); err != nil {
		return scn, nil, err
	}
	rows, err := readPlan(ctx, e.pool, runID, scn, false)
	if err != nil {
		return scn, nil, err
	}
	return scn, stepViews(scn, rows, Preview(planOf(rows), ticked)), nil
}

// refuseWaiting ends the steps of open questions that cannot go any more: their key, their system or their function is
// gone. The others are still asked about; a question without steps is closed and the run goes on. It returns how many
// questions it closed.
func (e *Engine) refuseWaiting(ctx context.Context, steps map[string][]uuid.UUID, by, why string) (int, error) {
	n := 0
	for wait, drafts := range steps {
		closed := false
		err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
			closed = false
			var runID uuid.UUID
			var raw []byte
			err := tx.QueryRow(ctx, `SELECT w.run_id, v.package -> 'scenarios' -> r.scenario FROM waits w JOIN runs r ON r.id = w.run_id
				JOIN agent_versions v ON v.id = r.agent_version_id WHERE w.id = $1 AND w.state = 'open' FOR UPDATE OF w`, wait).Scan(&runID, &raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // answered meanwhile: the step is refused before it is sent
			}
			if err != nil {
				return err
			}
			var scn Scenario
			if err := json.Unmarshal(raw, &scn); err != nil {
				return err
			}
			rows, err := readPlan(ctx, tx, runID, scn, false)
			if err != nil {
				return err
			}
			now := planOf(rows)
			for i := range now {
				if now[i].State == StepWaiting && slices.Contains(drafts, rows[i].Draft) {
					now[i].State, now[i].Detail = StepRefused, why
				}
			}
			next, status, errText := afterPlan(scn, now)
			if err := savePlan(ctx, tx, rows, now); err != nil || next == Approving {
				return err
			}
			if err := closeWait(ctx, tx, wait, by); err != nil {
				return err
			}
			closed = true
			return e.transition(ctx, tx, runID, Approving, next, status, errText, e.now(), 1)
		})
		if errors.Is(err, errStale) {
			continue
		}
		if err != nil {
			return n, err
		}
		if closed {
			n++
		}
	}
	return n, nil
}

// listEnd is how a plan ended with its steps, as the record of the run keeps them.
type listEnd struct {
	PlanEnd
	Actions []ActionEnd
}

// ActionEnd is what became of a step, without what it sent or got.
type ActionEnd struct {
	ID       string    `json:"id"`
	Function string    `json:"function"`
	State    StepState `json:"state"`
	Reason   string    `json:"reason,omitempty"`
}

// endOfList is how a run with a plan ends, whatever brought it to its record: a step cut on its way is unknown, one whose
// turn did not come is not run. ok is false for a run that ended before it had a plan.
func (e *Engine) endOfList(ctx context.Context, r runRow) (end listEnd, notice bool, write func(context.Context, pgx.Tx) error, ok bool, err error) {
	var made, lost int
	var midway []ActionEnd
	if len(r.Scn.Loop) > 0 {
		if err := e.settleLoop(ctx, r.ID); err != nil {
			return end, false, nil, false, err
		}
		asked, err := e.loopRows(ctx, r.ID)
		if err != nil {
			return end, false, nil, false, err
		}
		made, lost, midway, _ = loopEnd(asked)
	}
	var rows []changeRow
	if r.Scn.listed() {
		if rows, err = readPlan(ctx, e.pool, r.ID, r.Scn, true); err != nil {
			return end, false, nil, false, err
		}
	}
	if len(rows) == 0 && len(midway) == 0 {
		return end, false, nil, false, nil
	}
	now := planOf(rows)
	cut := slices.ContainsFunc(now, PlanStep.open)
	Next(now, true)
	stop := NotStopped
	switch {
	case r.Stopped && cut: // a stop that came with the last change stopped nothing
		stop = StoppedByUser
	case r.Status == StatusSuspended:
		stop = StoppedAgent
	}
	end.PlanEnd = EndOf(now, stop)
	if len(rows) == 0 { // only what the model changed itself: the run ends as it came here
		if end.Status = r.Status; end.Status == "" {
			end.Status = StatusOK
		}
		if r.Stopped {
			stop = StoppedByUser
		}
	}
	end.Done, end.Total, end.Actions = end.Done+made, end.Total+made+lost, midway
	if lost > 0 && end.Status == StatusOK {
		end.Status = StatusPartial // the model told people of it, and nobody knows whether it was done
	}
	if len(rows) > 0 && r.Status == StatusFailed && !cut {
		end.Status = StatusFailed // every step has ended, and the answer did not reach people
	}
	for i, s := range now {
		end.Actions = append(end.Actions, ActionEnd{ID: s.ID, Function: rows[i].Function, State: s.State, Reason: s.Reason})
	}
	// an answer tells people of the steps itself; a run that never answered needs the notice
	notice = end.Status == StatusFailed || end.Status == StatusPartial && cut
	return end, notice, func(ctx context.Context, tx pgx.Tx) error {
		if err := savePlan(ctx, tx, rows, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runs SET changes_total = $2, changes_done = $3 WHERE id = $1`, r.ID, end.Total, end.Done); err != nil {
			return err
		}
		if stop != StoppedByUser {
			return nil
		}
		// stopped before any change left: the same event may start again
		for _, q := range []string{`DELETE FROM idempotency WHERE run_id = $1`, `DELETE FROM deliveries WHERE run_id = $1`} {
			if _, err := tx.Exec(ctx, q+` AND NOT `+changeLeft, r.ID); err != nil {
				return err
			}
		}
		return nil
	}, true, nil
}

// singleEnd says whether the run has one action and people have to hear of it: it is made, or they said no.
func (e *Engine) singleEnd(ctx context.Context, r runRow) (bool, error) {
	if len(r.Scn.Actions) != 1 {
		return false, nil
	}
	rows, err := readPlan(ctx, e.pool, r.ID, r.Scn, false)
	return err == nil && len(rows) == 1 && (rows[0].State == StepDone || rows[0].State == StepRejected), err
}

// listMessage is the answer of a run with a plan: what the agent says and what became of the steps, when people were
// asked or something is not done. A template that speaks of the steps itself is left alone.
func (e *Engine) listMessage(ctx context.Context, r runRow) (driver.Message, []string, error) {
	m := driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities, Target: r.target(), Data: r.Output}
	rows, err := readPlan(ctx, e.pool, r.ID, r.Scn, false)
	if err != nil {
		return m, nil, err
	}
	now := planOf(rows)
	var asked bool
	if err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM waits WHERE run_id = $1)`, r.ID).Scan(&asked); err != nil {
		return m, nil, err
	}
	end := EndOf(now, NotStopped)
	tail := listTail(r, now, asked)
	rr := e.renderRun(r, StatusOK)
	if rr.Steps, err = e.stepsData(ctx, r, now); err != nil {
		return m, nil, err
	}
	rr.Changes = map[string]any{"done": end.Done, "total": end.Total}
	block := ""
	if asked { // the answer was shown with the question
		if block = render.DoneBlock; r.Status == StatusCancelled {
			block = render.RejectedBlock
		}
	}
	var parts []string
	if r.Scn.Template != "" {
		got, ok, err := render.Parts(r.Scn.Template, block, rr, r.Input, r.Output, nil)
		if err != nil {
			e.log.Warn("response template failed", "run_id", r.ID, "agent", r.Agent, "block", block, "err", err)
		} else if ok {
			parts = got
		}
	}
	m.Text = strings.Join(parts, "\n\n")
	switch {
	case tail == "", len(parts) > 0 && (strings.Contains(r.Scn.Template, ".steps") || strings.Contains(r.Scn.Template, ".changes")):
	case len(parts) > 0:
		parts = append(slices.Clone(parts[:len(parts)-1]), parts[len(parts)-1]+"\n\n"+tail)
		m.Text += "\n\n" + tail
	case asked:
		m.Text = tail
	default:
		m.Text = answerText("", r.Output) + "\n\n" + tail
	}
	return m, parts, nil
}

// listTail is what the core says of the steps under an answer: when people were asked or something is not done.
func listTail(r runRow, now []PlanStep, asked bool) string {
	end := EndOf(now, NotStopped)
	if !asked && end.Status == StatusOK {
		return ""
	}
	tail := fmt.Sprintf("**%s**: done %d of %d.", r.Agent, end.Done, end.Total)
	for _, s := range now {
		if s.missed() || s.State == StepDeclined {
			tail += "\n- " + scnWords(r.Scn, s)
		}
	}
	return tail
}

// changesPart names the part of an answer with what became of the steps: a client says it in the language of the
// person, one that cannot has the words of the core in Text.
const changesPart = "changes"

// stepEnd is a step in that part, the same as in the journal.
type stepEnd struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Function  string    `json:"function"`
	Important bool      `json:"important"`
	State     StepState `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	Detail    string    `json:"detail,omitempty"`
}

// tailPart is that part for an answer that ends with the words of the core; ok is false for any other.
func (e *Engine) tailPart(ctx context.Context, r runRow, text string) (p Part, ok bool, err error) {
	rows, err := readPlan(ctx, e.pool, r.ID, r.Scn, false)
	if err != nil {
		return p, false, err
	}
	now := planOf(rows)
	var tail string
	// whether people were asked changes nothing of the words, only whether they are said: the answer shows that
	if tail = listTail(r, now, true); !strings.HasSuffix(text, tail) {
		return p, false, nil
	}
	steps := make([]stepEnd, len(rows))
	for i, s := range now {
		steps[i] = stepEnd{ID: s.ID, Title: r.Scn.step(s.ID).name(), Function: rows[i].Function, Important: s.Important, State: s.State, Reason: s.Reason, Detail: s.Detail}
	}
	b, err := json.Marshal(map[string]any{"steps": steps})
	return Part{Type: "data", ID: changesPart, Name: changesPart, Text: tail, Data: b}, err == nil, err
}

// stepsData is what a template sees as .steps.
func (e *Engine) stepsData(ctx context.Context, r runRow, now []PlanStep) (map[string]any, error) {
	rows, err := e.pool.Query(ctx, `SELECT step, coalesce(function, ''), coalesce(sent, action), result FROM drafts WHERE run_id = $1 AND step IS NOT NULL`, r.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, s := range now {
		out[s.ID] = map[string]any{"title": r.Scn.step(s.ID).name(), "state": string(s.State), "reason": s.Reason}
	}
	var id, function string
	var action, result []byte
	values, _ := e.drv.Tools.(valueTools)
	_, err = pgx.ForEachRow(rows, []any{&id, &function, &action, &result}, func() error {
		if step, ok := out[id].(map[string]any); ok {
			for k, raw := range map[string][]byte{"input": action, "result": result} {
				var v any
				if raw != nil && json.Unmarshal(raw, &v) == nil {
					step[k] = v
				}
			}
			if values != nil && result != nil {
				step["answer"] = values.AnswerValues(ctx, e.toolScope(r, driver.ViaAction), function, result)
			}
		}
		return nil
	})
	return out, err
}

func scnWords(scn Scenario, s PlanStep) string {
	return escapeMentions(scn.step(s.ID).name() + ": " + s.words(scn))
}

// listParts are the changes of a run as calls in its answer in a talk.
func (e *Engine) listParts(ctx context.Context, r runRow) ([]Part, error) {
	rows, err := e.pool.Query(ctx, `SELECT id::text, function, coalesce(sent, action), coalesce(result, 'null'::jsonb) FROM drafts WHERE run_id = $1 AND called_at IS NOT NULL AND idx IS NOT NULL ORDER BY idx`, r.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Part, error) {
		p := Part{Type: "tool-call", State: "output-available"}
		var action, result json.RawMessage
		err := row.Scan(&p.ID, &p.Tool, &action, &result)
		p.ID = "action-" + p.ID
		p.Input, _ = capJSON(action, partLimit)
		p.Output, p.Truncated = capJSON(result, partLimit)
		return p, err
	})
}
