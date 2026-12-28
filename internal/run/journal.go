package run

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
)

// Kinds of rows in run_steps.
const (
	kindStage     = "stage"
	kindModelCall = "model_call"
	kindToolCall  = "tool_call"
	kindAction    = "action"
	kindDelivery  = "delivery"
	kindMessage   = "message" // a message of an answer, under its delivery
)

// maxSteps is how many steps under the stages one run records; the rest are counted.
const maxSteps = 10000

// stepWriter writes the steps of one attempt of a stage – calls of the model and of tools, the
// action, the delivery – under the open row of the stage, each write on its own within 2s, outside
// the transaction of the stage. After the first failed write it writes nothing more and only counts:
// a slow journal never holds up a run. What it could not write goes to the journal as events when
// the stage ends (flush). Methods are safe on nil: eval and stages without steps have no writer.
type stepWriter struct {
	e      *Engine
	runID  uuid.UUID
	org    uuid.UUID // the organization of the run: its masker
	parent int64
	agent  string
	scn    string

	mu        sync.Mutex
	broken    bool
	dropped   int
	queue     []queued
	steps     int // steps of the run when the attempt loaded it, then plus each written
	truncated int
	truncCost float64
	seqs      map[string]int64 // StepEvent.ID → seq of its row; 0 – the start was not written
	over      map[string]bool  // ids whose start was over the limit: the end adds its cost only
	sawCall   bool             // the driver reported calls of the model in this attempt

	bodies     bool  // bodies are kept: on for the installation and the agent
	bodyBytes  int64 // bodies of the run so far
	overBudget bool  // the bodies of the run are at their limit: no more are kept
	warn       bool  // the limit was hit in this attempt: the stage ends with run.warning
	threadCut  int   // parts of an answer cut over the limit of messages; the count of parts
}

// hadCalls says whether the driver reported any call of the model in the attempt.
func (w *stepWriter) hadCalls() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sawCall
}

// newStepWriter is the writer of an attempt of a stage that records steps.
func (e *Engine) newStepWriter(r runRow) *stepWriter {
	switch r.State {
	case Modeling, Executing, Responding:
	case Preparing:
		if len(r.Scn.Gather) == 0 {
			return nil
		}
	default:
		return nil
	}
	if r.StageSeq == 0 {
		return nil
	}
	return &stepWriter{e: e, runID: r.ID, org: r.Org, parent: r.StageSeq, agent: r.Agent, scn: r.Scenario, steps: r.SubSteps,
		seqs: map[string]int64{}, over: map[string]bool{},
		bodies: e.keepsBodies(r), bodyBytes: r.BodyBytes, overBudget: r.BodiesFull || r.BodyBytes >= e.maxRunBodies}
}

// queued is a write the writer sends with the next one: the end of a step waits for the start of the
// next step, or for the attempt to end (drain), so a step costs one round trip, not two.
type queued struct {
	sql  string
	args []any
	call bool // closes a call of the model or inserts a closed one
}

// send sends what is queued and then tail, if any, in one batch within the timeout; read gets the row
// of tail. False when the writer is broken or the batch failed, which breaks it.
func (w *stepWriter) send(ctx context.Context, tail *queued, read func(pgx.Row) error) bool {
	items := w.queue
	w.queue = nil
	if tail != nil {
		items = append(items, *tail)
	}
	if w.broken {
		return false
	}
	if len(items) == 0 {
		return true
	}
	wctx, cancel := context.WithTimeout(ctx, stepWriteTimeout)
	defer cancel()
	err := error(nil)
	if h := w.e.stepWriteHook; h != nil {
		err = h(wctx)
	}
	if err == nil {
		for _, q := range items {
			if q.call {
				w.e.beforeCallClose()
				break
			}
		}
		// one transaction without waiting for the disk: a step lost in a crash within the last fraction
		// of a second is the price; the commit of the stage flushes the log with the steps before it
		b := &pgx.Batch{}
		b.Queue("BEGIN")
		b.Queue("SET LOCAL synchronous_commit TO off")
		for _, q := range items {
			b.Queue(q.sql, q.args...)
		}
		b.Queue("COMMIT")
		br := w.e.pool.SendBatch(wctx, b)
		for range 2 {
			if _, eerr := br.Exec(); eerr != nil && err == nil {
				err = eerr
			}
		}
		for i := range items {
			if err != nil {
				break
			}
			if i == len(items)-1 && tail != nil {
				if rerr := read(br.QueryRow()); rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
					err = rerr
				}
				break
			}
			if _, eerr := br.Exec(); eerr != nil {
				err = eerr
				break
			}
		}
		if err == nil {
			_, err = br.Exec() // COMMIT
		}
		if cerr := br.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		w.broken = true
		w.e.log.Warn("journal: steps of the attempt are not written", "run_id", w.runID, "parent_seq", w.parent, "err", err)
		return false
	}
	return true
}

// drain sends the ends still queued: the attempt is over, nothing comes after them.
func (w *stepWriter) drain(ctx context.Context) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.send(ctx, nil, nil)
}

// room says whether one more step fits the limit of the run (the steps of the run are counted when
// the attempt loads it). A step over the limit is counted with its cost.
func (w *stepWriter) room(cost float64) bool {
	if w.broken {
		return false
	}
	if w.steps >= maxSteps {
		w.truncated++
		w.truncCost += cost
		return false
	}
	return true
}

// start records the start of a step, with the input of its body and the ends queued before it, and
// remembers its row by id.
func (w *stepWriter) start(ctx context.Context, kind, id, name string, at time.Time, input string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.startLocked(ctx, w.parent, kind, id, name, at, input)
}

// startUnder records the start of a step under the step started with parentID, not under the stage.
// When the parent was not written, neither is the step.
func (w *stepWriter) startUnder(ctx context.Context, parentID, kind, id, name string, at time.Time, input string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq := w.seqs[parentID]; seq != 0 {
		w.startLocked(ctx, seq, kind, id, name, at, input)
		return
	}
	w.drop()
	w.skip(id)
}

// startCall records the start of a call of the model with the messages it added.
func (w *stepWriter) startCall(ctx context.Context, id string, at time.Time, msgs []driver.CallMessage) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	input := ""
	if w.bodies {
		input = w.callInput(msgs)
	}
	w.startLocked(ctx, w.parent, kindModelCall, id, "", at, input)
}

func (w *stepWriter) startLocked(ctx context.Context, parent int64, kind, id, name string, at time.Time, input string) {
	if !w.room(0) {
		w.drop()
		w.skip(id)
		return
	}
	q := queued{sql: insertStartedSQL, args: []any{w.runID, parent, kind, name, atArg(at)}}
	if b, ok := w.admit(input); ok {
		q = queued{sql: startBodySQL, args: []any{w.runID, parent, kind, name, atArg(at), b.text, b.bytes, b.truncated}}
	}
	var seq int64
	ok := w.send(ctx, &q, func(row pgx.Row) error { return row.Scan(&seq) })
	if !ok {
		w.drop()
		w.skip(id)
		return
	}
	if seq != 0 {
		w.steps++
	}
	if id != "" {
		w.seqs[id] = seq
	}
}

// insertStartedSQL records the start of a step under the open stage parent; under a closed stage it
// records nothing.
const insertStartedSQL = `
	INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, started_at, finished_at)
	SELECT p.run_id, p.state, p.attempt, p.entry, $3, p.seq, 'running', $4, coalesce($5, now()), NULL
	FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE
	RETURNING seq`

// insertStarted records the start of a step under the open stage parent; under a closed stage it
// records nothing and returns 0.
func insertStarted(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runID uuid.UUID, parent int64, kind, name string, at time.Time) (int64, error) {
	var seq int64
	err := q.QueryRow(ctx, insertStartedSQL, runID, parent, kind, name, atArg(at)).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil // the stage is closed already: a late step records nothing
	}
	return seq, err
}

// skip remembers a start that was not written, so its end is not counted again.
func (w *stepWriter) skip(id string) {
	if id == "" {
		return
	}
	w.seqs[id] = 0
	if !w.broken {
		w.over[id] = true
	}
}

// drop counts a step that is not written because of a failed write; one over the limit is counted
// as truncated by room.
func (w *stepWriter) drop() {
	if w.broken {
		w.dropped++
	}
}

// end queues the end of a step started with the id, with the output of its body; a step that ended
// without a recorded start is queued as a closed row without a body.
func (w *stepWriter) end(ctx context.Context, kind, id, name, status, errText string, at time.Time, output string) {
	if w == nil {
		return
	}
	errText = w.e.mask.In(ctx).String(errText)
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq, ok := w.seqs[id]; ok && id != "" {
		if seq == 0 || w.broken {
			return // not written, counted at the start; or nothing is written any more
		}
		w.queue = append(w.queue, queued{sql: `
			UPDATE run_steps SET status = $3, error = $4, finished_at = coalesce($5, now()), updated_at = now()
			WHERE run_id = $1 AND seq = $2 AND status = 'running'`, args: []any{w.runID, seq, status, errText, atArg(at)}})
		w.queueOutput(seq, output)
		return
	}
	if !w.room(0) {
		w.drop()
		return
	}
	w.steps++
	w.queue = append(w.queue, queued{sql: `
		INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, error, started_at, finished_at)
		SELECT p.run_id, p.state, p.attempt, p.entry, $3, p.seq, $4, $5, $6, coalesce($7, now()), coalesce($7, now())
		FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE`,
		args: []any{w.runID, w.parent, kind, status, name, errText, atArg(at)}})
}

// endCall queues the end of a call of the model with what it consumed and its answer; it adds to the
// run once.
func (w *stepWriter) endCall(ctx context.Context, id, errText string, u driver.Usage, at time.Time, output string) {
	if w == nil {
		return
	}
	errText = w.e.mask.In(ctx).String(errText)
	status := stepOK
	if errText != "" {
		status = stepFailed
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq, ok := w.seqs[id]; ok && id != "" {
		if seq == 0 {
			if w.over[id] {
				w.truncCost += u.Cost
			}
			return
		}
		if w.broken {
			return
		}
		sql, args := closeCallSQL(w.runID, seq, status, errText, u, at)
		w.queue = append(w.queue, queued{sql: sql, args: args, call: true})
		w.queueOutput(seq, output)
		return
	}
	if !w.room(u.Cost) {
		w.drop()
		return
	}
	w.steps++
	sql, args := insertClosedCallSQL(w.runID, w.parent, status, errText, u, at)
	w.queue = append(w.queue, queued{sql: sql, args: args, call: true})
}

// flush writes, in the transaction that ends the stage, what the attempt could not record.
func (w *stepWriter) flush(ctx context.Context, tx pgx.Tx) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	parent := w.parent
	if w.dropped > 0 {
		if err := w.e.writeEvent(ctx, tx, journalEvent{Kind: eventStepDropped, RunID: &w.runID, StepSeq: &parent,
			Agent: w.agent, Scenario: w.scn, Data: map[string]int{"count": w.dropped}}); err != nil {
			return err
		}
	}
	if w.truncated > 0 {
		if err := w.e.writeEvent(ctx, tx, journalEvent{Kind: eventStepsTruncated, RunID: &w.runID, StepSeq: &parent,
			Agent: w.agent, Scenario: w.scn, Data: map[string]any{"count": w.truncated, "cost": w.truncCost}}); err != nil {
			return err
		}
	}
	if w.warn {
		if err := w.e.writeEvent(ctx, tx, journalEvent{Kind: eventRunWarning, RunID: &w.runID, StepSeq: &parent,
			Agent: w.agent, Scenario: w.scn, Data: map[string]any{"reason": "bodies_limit", "limit": w.e.maxRunBodies}}); err != nil {
			return err
		}
	}
	if w.threadCut > 0 {
		if err := w.e.writeEvent(ctx, tx, journalEvent{Kind: eventRunWarning, RunID: &w.runID, StepSeq: &parent,
			Agent: w.agent, Scenario: w.scn, Data: map[string]any{"reason": "thread_truncated", "parts": w.threadCut}}); err != nil {
			return err
		}
	}
	w.dropped, w.truncated, w.truncCost, w.warn, w.threadCut = 0, 0, 0, false, 0
	return nil
}

// stepCounts are what flush writes and forgets: a transaction that did not go through needs them again.
type stepCounts struct {
	dropped, truncated int
	truncCost          float64
	warn               bool
	threadCut          int
}

func (w *stepWriter) counts() stepCounts {
	if w == nil {
		return stepCounts{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return stepCounts{w.dropped, w.truncated, w.truncCost, w.warn, w.threadCut}
}

func (w *stepWriter) setCounts(c stepCounts) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dropped, w.truncated, w.truncCost, w.warn, w.threadCut = c.dropped, c.truncated, c.truncCost, c.warn, c.threadCut
}

// warnUnflushed reports what an attempt that ends without a transaction (a deferred turn) could not
// record: there is nowhere to write it.
func (w *stepWriter) warnUnflushed() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dropped > 0 || w.truncated > 0 || w.warn || w.threadCut > 0 {
		w.e.log.Warn("journal: steps of a deferred attempt not recorded", "run_id", w.runID,
			"dropped", w.dropped, "truncated", w.truncated, "truncated_cost", w.truncCost, "bodies_limit", w.warn)
	}
}

// observe records the events of the model step as steps, then passes them to the answer of a
// conversation when there is one.
func (e *Engine) observe(ctx context.Context, r runRow, w *stepWriter) func(driver.StepEvent) {
	parts, count := e.progress(ctx, r), e.countCalls(r)
	if w == nil && parts == nil && count == nil {
		return nil
	}
	return withoutTexts(func(ev driver.StepEvent) {
		if count != nil {
			count(ev)
		}
		if w == nil {
			if parts != nil {
				parts(ev)
			}
			return
		}
		if ev.Kind == driver.ModelCallStarted || ev.Kind == driver.ModelCallEnded {
			w.mu.Lock()
			w.sawCall = true
			w.mu.Unlock()
		}
		switch ev.Kind {
		case driver.ModelCallStarted:
			var msgs []driver.CallMessage
			if ev.Call != nil {
				msgs = ev.Call.Messages
			}
			w.startCall(ctx, ev.ID, ev.At, msgs)
		case driver.ModelCallEnded:
			var u driver.Usage
			var out string
			if ev.Call != nil {
				u, out = ev.Call.Usage, callOutput(ev.Call.Response)
			}
			w.endCall(ctx, ev.ID, ev.Error, u, ev.At, out)
		case driver.ToolCalled:
			w.start(ctx, kindToolCall, ev.ID, ev.Tool, ev.At, string(ev.Input))
		case driver.ToolAnswered:
			status := stepOK
			if ev.Error != "" {
				status = stepFailed
			}
			w.end(ctx, kindToolCall, ev.ID, ev.Tool, status, ev.Error, ev.At, string(ev.Output))
		}
		if parts != nil {
			parts(ev)
		}
	})
}

// countCalls tells the metrics of every call of the model in a step; nil without metrics.
func (e *Engine) countCalls(r runRow) func(driver.StepEvent) {
	if e.metrics == nil {
		return nil
	}
	began := map[string]time.Time{}
	var mu sync.Mutex
	return func(ev driver.StepEvent) {
		at := ev.At
		if at.IsZero() {
			at = e.now()
		}
		mu.Lock()
		defer mu.Unlock()
		switch ev.Kind {
		case driver.ModelCallStarted:
			began[ev.ID] = at
		case driver.ModelCallEnded:
			err := ev.Cause
			if err == nil && ev.Error != "" {
				err = errors.New(ev.Error)
			}
			start, ok := began[ev.ID]
			if !ok {
				start = at
			}
			delete(began, ev.ID)
			e.metrics.ModelCall(r.Scn.ModelClass, err, at.Sub(start))
		}
	}
}

// beforeCallClose is the hook of tests before a call closes or a closed call is inserted.
func (e *Engine) beforeCallClose() {
	if f := e.callCloseHook; f != nil {
		f()
	}
}
