package run

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/tools"
)

// Kinds of journal events: what happened to the journal of a run itself.
const (
	eventStepDropped     = "step.dropped"       // steps not written after a failed write: {"count": N}
	eventStepsTruncated  = "steps.truncated"    // steps over the limit of a run: {"count": N, "cost": C}
	eventUsageReconciled = "usage.reconciled"   // usage the driver reported beyond the recorded calls
	eventToolsEnded      = "run.tools_ended"    // the model answered with no tools left: {"reason": "steps" | "calls" | "tokens"}
	eventBudget          = "run.budget"         // the run is over its token limit: overBudget
	eventEstimated       = "usage.estimated"    // the provider told no usage of a call: its tokens are counted by the texts
	eventFailureNotice   = "run.failure_notice" // the notice of a run without an answer: failureNotice
)

// journalEvent is a row of journal_events. A run is optional: tools and eval write events without one.
type journalEvent struct {
	Kind            string
	RunID           *uuid.UUID
	StepSeq         *int64
	Agent, Scenario string
	Data            any
}

// writeEvent is the only writer of journal_events: in the transaction it is given, the data masked.
func (e *Engine) writeEvent(ctx context.Context, tx pgx.Tx, ev journalEvent) error {
	data := json.RawMessage(`{}`)
	if ev.Data != nil {
		b, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		data = e.mask.In(ctx).JSON(b)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO journal_events (kind, run_id, step_seq, agent, scenario, data) VALUES ($1, $2, $3, $4, $5, $6)`,
		ev.Kind, ev.RunID, ev.StepSeq, ev.Agent, ev.Scenario, []byte(data))
	return err
}

// ToolEvent writes an event of the tools port in a transaction of its own, within 2 seconds: the guard
// calls it, and a failure never fails the call (the guard logs it).
func (e *Engine) ToolEvent(ctx context.Context, ev tools.Event) error {
	// a call cut by a stop still records what happened to it
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	je := journalEvent{Kind: ev.Kind, Agent: ev.Agent, Scenario: ev.Scenario, Data: ev.Data}
	if ev.RunID != "" {
		if id, err := uuid.Parse(ev.RunID); err == nil {
			je.RunID = &id
		}
		if ev.StageSeq != 0 {
			seq := ev.StageSeq
			je.StepSeq = &seq
		}
	}
	return pgx.BeginFunc(wctx, e.pool, func(tx pgx.Tx) error { return e.writeEvent(wctx, tx, je) })
}
