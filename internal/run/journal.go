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
	parent int64
	agent  string
	scn    string

	mu        sync.Mutex
	broken    bool
	dropped   int
	counted   bool
	steps     int // steps of the run when the attempt started writing, then plus each written
	truncated int
	truncCost float64
	seqs      map[string]int64 // StepEvent.ID → seq of its row; 0 – the start was not written
	over      map[string]bool  // ids whose start was over the limit: the end adds its cost only
	sawCall   bool             // the driver reported calls of the model in this attempt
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
	default:
		return nil
	}
	if r.StageSeq == 0 {
		return nil
	}
	return &stepWriter{e: e, runID: r.ID, parent: r.StageSeq, agent: r.Agent, scn: r.Scenario, seqs: map[string]int64{}, over: map[string]bool{}}
}

// write runs one write of the journal within the timeout; false when the writer is broken or the
// write failed, which breaks it.
func (w *stepWriter) write(ctx context.Context, f func(ctx context.Context) error) bool {
	if w.broken {
		return false
	}
	wctx, cancel := context.WithTimeout(ctx, stepWriteTimeout)
	defer cancel()
	err := error(nil)
	if h := w.e.stepWriteHook; h != nil {
		err = h(wctx)
	}
	if err == nil {
		err = f(wctx)
	}
	if err != nil {
		w.broken = true
		w.e.log.Warn("journal: steps of the attempt are not written", "run_id", w.runID, "parent_seq", w.parent, "err", err)
		return false
	}
	return true
}

// room says whether one more step fits the limit of the run; the first call counts the steps already
// written. A step over the limit is counted with its cost.
func (w *stepWriter) room(ctx context.Context, cost float64) bool {
	if !w.counted {
		ok := w.write(ctx, func(ctx context.Context) error {
			return w.e.pool.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind <> 'stage'`, w.runID).Scan(&w.steps)
		})
		if !ok {
			return false
		}
		w.counted = true
	}
	if w.steps >= maxSteps {
		w.truncated++
		w.truncCost += cost
		return false
	}
	return true
}

// start records the start of a step and remembers its row by id.
func (w *stepWriter) start(ctx context.Context, kind, id, name string, at time.Time) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.room(ctx, 0) {
		w.drop()
		w.skip(id)
		return
	}
	var seq int64
	ok := w.write(ctx, func(ctx context.Context) (err error) {
		seq, err = insertStarted(ctx, w.e.pool, w.runID, w.parent, kind, name, at)
		return err
	})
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

// insertStarted records the start of a step under the open stage parent; under a closed stage it
// records nothing and returns 0.
func insertStarted(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runID uuid.UUID, parent int64, kind, name string, at time.Time) (int64, error) {
	var seq int64
	err := q.QueryRow(ctx, `
		INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, started_at, finished_at)
		SELECT p.run_id, p.state, p.attempt, p.entry, $3, p.seq, 'running', $4, coalesce($5, now()), NULL
		FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE
		RETURNING seq`, runID, parent, kind, name, atArg(at)).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil // the stage is closed already: a late step records nothing
	}
	return seq, err
}

// drop counts a step that is not written because of a failed write; one over the limit is counted
// as truncated by room.
func (w *stepWriter) drop() {
	if w.broken {
		w.dropped++
	}
}

// end records the end of a step started with the id; a step that ended without a recorded start is
// recorded closed.
func (w *stepWriter) end(ctx context.Context, kind, id, name, status, errText string, at time.Time) {
	if w == nil {
		return
	}
	errText = w.e.mask.String(errText)
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq, ok := w.seqs[id]; ok && id != "" {
		if seq == 0 {
			return // not written, counted at the start
		}
		w.write(ctx, func(ctx context.Context) error {
			_, err := w.e.pool.Exec(ctx, `
				UPDATE run_steps SET status = $3, error = $4, finished_at = coalesce($5, now()), updated_at = now()
				WHERE run_id = $1 AND seq = $2 AND status = 'running'`, w.runID, seq, status, errText, atArg(at))
			return err
		})
		return
	}
	if w.broken {
		return // its start was counted, or the writer broke before it
	}
	if !w.room(ctx, 0) {
		w.drop()
		return
	}
	ok := w.write(ctx, func(ctx context.Context) error {
		tag, err := w.e.pool.Exec(ctx, `
			INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, error, started_at, finished_at)
			SELECT p.run_id, p.state, p.attempt, p.entry, $3, p.seq, $4, $5, $6, coalesce($7, now()), coalesce($7, now())
			FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE`,
			w.runID, w.parent, kind, status, name, errText, atArg(at))
		if err == nil && tag.RowsAffected() > 0 {
			w.steps++
		}
		return err
	})
	if !ok {
		w.drop()
	}
}

// endCall records the end of a call of the model with what it consumed, adding it to the run once.
func (w *stepWriter) endCall(ctx context.Context, id, errText string, u driver.Usage, at time.Time) {
	if w == nil {
		return
	}
	errText = w.e.mask.String(errText)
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
		w.write(ctx, func(ctx context.Context) error {
			w.e.beforeCallClose()
			return closeCall(ctx, w.e.pool, w.runID, seq, status, errText, u, at)
		})
		return
	}
	if w.broken {
		return
	}
	if !w.room(ctx, u.Cost) {
		w.drop()
		return
	}
	ok := w.write(ctx, func(ctx context.Context) error {
		w.e.beforeCallClose()
		return insertClosedCall(ctx, w.e.pool, w.runID, w.parent, status, errText, u, at)
	})
	if ok {
		w.steps++
	} else {
		w.drop()
	}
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
	w.dropped, w.truncated, w.truncCost = 0, 0, 0
	return nil
}

// warnUnflushed reports what an attempt that ends without a transaction (a deferred turn) could not
// record: there is nowhere to write it.
func (w *stepWriter) warnUnflushed() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dropped > 0 || w.truncated > 0 {
		w.e.log.Warn("journal: steps of a deferred attempt not recorded", "run_id", w.runID,
			"dropped", w.dropped, "truncated", w.truncated, "truncated_cost", w.truncCost)
	}
}

// observe records the events of the model step as steps, then passes them to the answer of a
// conversation when there is one.
func (e *Engine) observe(ctx context.Context, r runRow, w *stepWriter) func(driver.StepEvent) {
	parts := e.progress(ctx, r)
	if w == nil {
		return parts
	}
	return func(ev driver.StepEvent) {
		if ev.Kind == driver.ModelCallStarted || ev.Kind == driver.ModelCallEnded {
			w.mu.Lock()
			w.sawCall = true
			w.mu.Unlock()
		}
		switch ev.Kind {
		case driver.ModelCallStarted:
			w.start(ctx, kindModelCall, ev.ID, "", ev.At)
		case driver.ModelCallEnded:
			var u driver.Usage
			if ev.Call != nil {
				u = ev.Call.Usage
			}
			w.endCall(ctx, ev.ID, ev.Error, u, ev.At)
		case driver.ToolCalled:
			w.start(ctx, kindToolCall, ev.ID, ev.Tool, ev.At)
		case driver.ToolAnswered:
			status := stepOK
			if ev.Error != "" {
				status = stepFailed
			}
			w.end(ctx, kindToolCall, ev.ID, ev.Tool, status, ev.Error, ev.At)
		}
		if parts != nil {
			parts(ev)
		}
	}
}

// beforeCallClose is the hook of tests before a call closes or a closed call is inserted.
func (e *Engine) beforeCallClose() {
	if f := e.callCloseHook; f != nil {
		f()
	}
}
