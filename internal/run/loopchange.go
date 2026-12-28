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

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tools"
)

// The changes a model makes itself while it works (spec.changes). Each is a row of drafts like a step of the list, with
// the same rights and the same mark before it leaves, but without a place in the list (idx): it is no part of the plan.

// loopStep is how the step of such a row begins; a step of a package never does.
const loopStep = "~"

// loopRow is a change the model asked for, as it is stored.
type loopRow struct {
	Function, Fingerprint, Target string
	Action, Result                json.RawMessage
	State                         StepState
	Detail                        string
	Called                        bool
}

// loopTools is the tools port that knows what a model may change itself.
type loopTools interface {
	systemActions
	LoopChanges(ctx context.Context, s driver.ToolScope, trial bool) (driver.ToolList, error)
}

// changePort lets the model make the changes of the scenario; every other call goes to the port under it.
type changePort struct {
	driver.ScopedTools
	e    *Engine
	r    runRow
	w    *stepWriter
	port loopTools

	mu     sync.Mutex // one change at a time
	next   int
	made   map[string]int       // calls by function: what left, or may have
	total  int                  // the same of the whole run, with those by keys of the installation
	done   map[string][]loopRow // of earlier attempts, by fingerprint: a repeated call gets the answer of the first
	shut   map[string]bool      // function and target with an unknown outcome
	warned map[string]loopRow   // function and target changed in an earlier attempt, not told of yet
}

func targetKey(function, target string) string { return function + "\x00" + target }

// newChangePort reads what earlier attempts of the run changed: a change marked and not ended has an unknown outcome.
func (e *Engine) newChangePort(ctx context.Context, under driver.ScopedTools, r runRow, w *stepWriter) (*changePort, []loopRow, error) {
	t, ok := e.drv.Tools.(loopTools)
	if !ok {
		return nil, nil, &driver.ErrNotConfigured{Port: "tools"}
	}
	if err := e.settleLoop(ctx, r.ID); err != nil {
		return nil, nil, err
	}
	rows, err := e.loopRows(ctx, r.ID)
	if err != nil {
		return nil, nil, err
	}
	p := &changePort{ScopedTools: under, e: e, r: r, w: w, port: t, next: len(rows), made: map[string]int{}, done: map[string][]loopRow{},
		shut: map[string]bool{}, warned: map[string]loopRow{}}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM tool_calls_started WHERE run_id = $1`, r.ID).Scan(&p.total); err != nil {
		return nil, nil, err
	}
	for _, c := range rows {
		if !c.Called {
			continue
		}
		p.made[c.Function]++
		p.total++
		switch at := targetKey(c.Function, c.Target); c.State {
		case StepDone:
			p.done[c.Fingerprint] = append(p.done[c.Fingerprint], c)
			p.warned[at] = c
		case StepUnknown:
			p.shut[at] = true
		}
	}
	return p, rows, nil
}

// settleLoop ends the changes of attempts that are over: one marked and not ended has an unknown outcome.
func (e *Engine) settleLoop(ctx context.Context, run uuid.UUID) error {
	return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE drafts SET state = CASE WHEN called_at IS NULL THEN $2 ELSE $3 END, reason = CASE WHEN called_at IS NULL THEN $4 ELSE '' END,
				detail = CASE WHEN called_at IS NULL THEN '' ELSE 'the previous attempt was interrupted' END
			WHERE run_id = $1 AND step LIKE '`+loopStep+`%' AND state = 'planned' RETURNING id`, run, string(StepNotRun), string(StepUnknown), WhyStopped)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil || len(ids) == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tool_changes c SET outcome = $2, finished_at = now() FROM drafts d
			WHERE d.id = c.draft_id AND d.id = ANY($1) AND d.state = $3 AND c.outcome = ''`, ids, ChangeUnknown, string(StepUnknown)); err != nil {
			return err
		}
		return stepsEnded(ctx, tx, ids)
	})
}

// loopEnd is what the model of a run changed itself: how much is made and how much may have been.
func loopEnd(rows []loopRow) (done, unknown int, ends []ActionEnd, words string) {
	var made []string
	for i, c := range rows {
		ends = append(ends, ActionEnd{ID: fmt.Sprint(loopStep, i+1), Function: c.Function, State: c.State})
		said := strings.TrimSpace(c.Function + " " + plain(c.Target))
		switch c.State {
		case StepDone:
			done++
			made = append(made, said)
		case StepUnknown:
			unknown++
			made = append(made, said+" (nobody knows whether it was done)")
		}
	}
	return done, unknown, ends, strings.Join(made, ", ")
}

// loopRows are the changes the model of a run asked for, in their order.
func (e *Engine) loopRows(ctx context.Context, run uuid.UUID) ([]loopRow, error) {
	rows, err := e.pool.Query(ctx, `SELECT function, fingerprint, coalesce(bound ->> 'target', ''), action, result, state, coalesce(detail, ''), called_at IS NOT NULL
		FROM drafts WHERE run_id = $1 AND step LIKE '`+loopStep+`%' ORDER BY substr(step, 2)::int`, run)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[loopRow])
}

// staleReads leaves of what the model read before the last change of the run only that it was read: the system may be
// another by now. What people attached does not change with it.
func (e *Engine) staleReads(ctx context.Context, run uuid.UUID, calls []readRow, sources []driver.Source) error {
	var last *time.Time
	if err := e.pool.QueryRow(ctx, `SELECT max(called_at) FROM drafts WHERE run_id = $1 AND step LIKE '`+loopStep+`%'`, run).Scan(&last); err != nil || last == nil {
		return err
	}
	for i, c := range calls {
		if c.At.Before(*last) && c.Tool != ReadTool && c.Tool != LinksTool {
			sources[i].Text, sources[i].Cut, sources[i].Bare = "read before a change this run made", false, true
		}
	}
	return nil
}

// loopHistory tells a new attempt what earlier ones changed.
func loopHistory(rows []loopRow) (out []driver.DoneCall) {
	for _, c := range rows {
		d := driver.DoneCall{Tool: c.Function, Args: string(c.Action)}
		switch c.State {
		case StepDone:
			d.Result = string(c.Result)
		case StepUnknown:
			d.Result = "nobody knows whether it was done, it is not made again: look at the system before you say anything of it"
		case StepRefused:
			d.Failed = c.Detail
		default:
			continue
		}
		out = append(out, d)
	}
	return out
}

func (p *changePort) max(tool string) int {
	for _, c := range p.r.Scn.Loop {
		if c.Function == tool {
			return c.Max
		}
	}
	return 0
}

// scope is that of an action: the same rights, the same object of the event.
func (p *changePort) scope(tool string, draft uuid.UUID) (runRow, driver.ToolScope) {
	r := p.r.only(ActionStep{Function: tool}, draft)
	s := p.e.toolScope(r, driver.ViaAction)
	s.Shadow = false // whether it would go is asked in shadow too; that nothing leaves is seen to in Call
	return r, s
}

func (p *changePort) List(ctx context.Context) (driver.ToolList, error) {
	l, err := p.ScopedTools.List(ctx)
	if err != nil {
		return l, err
	}
	_, s := p.scope("", uuid.Nil)
	s.Declared = nil
	for _, c := range p.r.Scn.Loop {
		s.Declared = append(s.Declared, c.Function)
	}
	more, err := p.port.LoopChanges(ctx, s, false)
	if err != nil {
		return l, err
	}
	l.Defs = append(slices.Clone(l.Defs), more.Defs...)
	l.Unavailable = append(slices.Clone(l.Unavailable), more.Unavailable...)
	return l, nil
}

// AnswerNow is of the port under it.
func (p *changePort) AnswerNow() bool { return answerNow(p.ScopedTools) }

func (p *changePort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	most := p.max(tool)
	if most == 0 {
		return p.ScopedTools.Call(ctx, tool, args)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	say := func(format string, a ...any) (json.RawMessage, error) { // the model goes on from it
		return nil, &driver.ToolError{Text: p.e.mask.In(ctx).String(fmt.Sprintf(format, a...))}
	}
	fp, err := Fingerprint(args)
	if err != nil {
		return say("the arguments are not JSON")
	}
	if was := p.done[fp]; len(was) > 0 && was[0].Function == tool {
		p.done[fp] = was[1:]
		delete(p.warned, targetKey(tool, was[0].Target))
		b, _ := json.Marshal(map[string]any{"note": "already done in an earlier attempt, not made again", "result": was[0].Result})
		return b, nil
	}
	r, s := p.scope(tool, uuid.NewSHA1(p.r.ID, fmt.Appendf(nil, "loop/%d", p.next+1)))
	need, err := p.port.ActionNeed(ctx, s, tool, args)
	switch {
	case errors.Is(err, driver.ErrDenied):
		return say("not done: %s", err)
	case err != nil:
		return nil, err
	case need == nil:
		return say("not done: %s does not go with a key of the owner of the agent", tool)
	case need.Person && need.Reason == tools.NeedOtherTarget:
		return say("not done: this run may change only %s, the one its event is about", s.Target)
	case need.Person:
		return say("not done: a person has to look at it first")
	}
	at := targetKey(tool, need.Change.Target)
	switch was, again := p.warned[at]; {
	case p.shut[at]:
		return say("not done: an earlier %s has an unknown outcome, it is not made again. Look at the system and tell people what you see", tool)
	case p.made[tool] >= most:
		return say("not done: a run calls %s at most %d times", tool, most)
	case p.e.maxChanges > 0 && p.total >= p.e.maxChanges:
		return say("not done: a run makes at most %d changes in this installation", p.e.maxChanges)
	case again:
		delete(p.warned, at)
		return say("not done yet: an earlier attempt of this run made the same change with other arguments: %s. If it is needed once more, call it again", was.Action)
	}
	d := draftRow{ID: r.Draft, Action: args, Access: (*changeNeed)(need).access(), Bound: need.Change, Fingerprint: fp}
	state, reason := StepPlanned, ""
	if p.r.Env.Shadow {
		state, reason = StepNotRun, WhyShadow
	}
	p.next++
	if _, err := p.e.pool.Exec(ctx, `INSERT INTO drafts (id, run_id, step, function, action, fingerprint, initiator, confirm, state, reason, access_id, bound)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'none', $8, $9, $10, $11)`, d.ID, r.ID, fmt.Sprint(loopStep, p.next), tool, []byte(p.e.mask.In(ctx).JSON(args)), fp,
		r.Env.Initiator.ID, string(state), reason, d.Access, (*changeNeed)(need).bound()); err != nil {
		return nil, fmt.Errorf("%w: the change is not written down: %w", driver.ErrNotSent, err)
	}
	if p.r.Env.Shadow {
		return say("not done: the agent is in shadow and changes nothing. Do not say in your answer that it was done")
	}
	return p.send(ctx, r, s, d, tool, at, say)
}

// send makes a change that is written down, at most once.
func (p *changePort) send(ctx context.Context, r runRow, s driver.ToolScope, d draftRow, tool, at string, say func(string, ...any) (json.RawMessage, error)) (json.RawMessage, error) {
	step := ctx
	// neither a core that stops nor a person who stops the run cuts a change on its way
	ctx, finished := driver.Finish(context.WithoutCancel(ctx), 0)
	defer finished()
	marked := false
	s.BeforeSend = func(ctx context.Context, raw json.RawMessage) error {
		if driver.HandingOver(step) || step.Err() != nil {
			return fmt.Errorf("%w: %w", driver.ErrNotSent, driver.ErrHandover)
		}
		var ch integration.Change
		if err := json.Unmarshal(raw, &ch); err != nil {
			return err
		}
		err := p.e.beforeSend(ctx, r, d, ch, false)
		marked = err == nil
		return err
	}
	res, err := p.e.drv.Tools.Call(driver.AtMostOnce(ctx), s, tool, d.Action)
	res = openText(p.e.mask.In(ctx).JSON(res))
	end := func(state StepState, reason, detail string) error {
		return p.e.keep(ctx, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, p.e.pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE drafts SET state = $2, reason = $3, detail = $4, result = $5 WHERE id = $1`, d.ID, string(state), reason,
					p.e.mask.In(ctx).String(detail), nullJSON(res)); err != nil {
					return err
				}
				return stepsEnded(ctx, tx, []uuid.UUID{d.ID})
			})
		})
	}
	if marked {
		p.made[tool]++
		p.total++
	}
	switch {
	case err != nil && !marked:
		if stopped, serr := stoppedNow(ctx, p.e.pool, r.ID); serr == nil && stopped {
			_ = end(StepNotRun, WhyStopped, "")
			return nil, p.cut()
		}
		if errors.Is(err, driver.ErrHandover) {
			_ = end(StepNotRun, WhyStopped, "")
			return nil, err
		}
		_ = end(StepRefused, "", err.Error())
		return say("not done: %s", err)
	case errors.Is(err, driver.ErrRefused):
		p.e.settle(ctx, r, d, ChangeRefused)
		_ = end(StepRefused, "", err.Error())
	case errors.Is(err, driver.ErrNotSent):
		if uerr := p.e.unmark(ctx, d); uerr != nil {
			return nil, uerr // the next attempt finds it marked: unknown
		}
		p.made[tool]--
		p.total--
		_ = end(StepNotRun, "", err.Error())
	case err != nil, !marked:
		why := "it was not marked before it went"
		if err != nil {
			why = strings.TrimPrefix(fromError(err, driver.ErrOutcomeUnknown), driver.ErrOutcomeUnknown.Error()+": ")
		}
		p.shut[at] = true
		p.e.settle(ctx, r, d, ChangeUnknown)
		_ = end(StepUnknown, "", why)
		err = fmt.Errorf("nobody knows whether it was done (%s). It is not made again: look at the system and tell people what you see", why)
	default:
		if werr := p.e.keep(ctx, func(ctx context.Context) error {
			_, err := p.e.pool.Exec(ctx, `UPDATE tool_changes SET outcome = $2, finished_at = now() WHERE draft_id = $1`, d.ID, ChangeDone)
			return err
		}); werr != nil {
			return nil, werr
		}
		if werr := end(StepDone, "", ""); werr != nil {
			return nil, werr
		}
		p.e.changeEvent(ctx, r, d.Bound, d, ChangeDone)
	}
	// it has ended; a person may have stopped the run meanwhile: the model has nobody to answer to
	if stopped, serr := stoppedNow(ctx, p.e.pool, r.ID); serr == nil && stopped {
		return nil, p.cut()
	}
	if err != nil {
		return say("%s", err)
	}
	return res, nil
}

// cut ends the work of the model of a run people have stopped: a driver goes on from no such error.
func (p *changePort) cut() error { return fmt.Errorf("%w: %w", driver.ErrNotConnected, errRunStopped) }

// loopFunctions are the names of what the model may change itself.
func (s Scenario) loopFunctions() []string {
	out := make([]string, len(s.Loop))
	for i, c := range s.Loop {
		out[i] = c.Function
	}
	return out
}

// evalChanges is the port of an evaluation and of a trial: the model asks for a change as it would live, and nothing goes.
type evalChanges struct {
	driver.ScopedTools
	tools loopTools
	scope driver.ToolScope
	loop  []LoopChange

	mu    sync.Mutex
	asked []EvalAction
}

func (p *evalChanges) List(ctx context.Context) (driver.ToolList, error) {
	l, err := p.ScopedTools.List(ctx)
	if err != nil {
		return l, err
	}
	more, err := p.tools.LoopChanges(ctx, p.scope, true)
	l.Defs, l.Unavailable = append(slices.Clone(l.Defs), more.Defs...), append(slices.Clone(l.Unavailable), more.Unavailable...)
	return l, err
}

func (p *evalChanges) AnswerNow() bool { return answerNow(p.ScopedTools) }

func (p *evalChanges) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	i := slices.IndexFunc(p.loop, func(c LoopChange) bool { return c.Function == tool })
	if i < 0 {
		return p.ScopedTools.Call(ctx, tool, args)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, a := range p.asked {
		if a.Function == tool {
			n++
		}
	}
	if n >= p.loop[i].Max {
		return nil, &driver.ToolError{Text: fmt.Sprintf("not done: a run calls %s at most %d times", tool, p.loop[i].Max)}
	}
	if !json.Valid(args) {
		return nil, &driver.ToolError{Text: "the arguments are not JSON"}
	}
	p.asked = append(p.asked, EvalAction{ID: fmt.Sprint(loopStep, len(p.asked)+1), Title: tool, Function: tool, Args: args})
	return json.RawMessage(`{"note":"this is a trial: a live run makes the change here, now nothing was changed. What you read next is as it was before"}`), nil
}

// attempt forgets what a refused answer asked for.
func (p *evalChanges) attempt() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = nil
}
