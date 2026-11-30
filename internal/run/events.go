package run

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Kinds of journal events: what happened to the journal of a run itself.
const (
	eventStepDropped     = "step.dropped"     // steps not written after a failed write: {"count": N}
	eventStepsTruncated  = "steps.truncated"  // steps over the limit of a run: {"count": N, "cost": C}
	eventUsageReconciled = "usage.reconciled" // usage the driver reported beyond the recorded calls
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
		data = e.mask.JSON(b)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO journal_events (kind, run_id, step_seq, agent, scenario, data) VALUES ($1, $2, $3, $4, $5, $6)`,
		ev.Kind, ev.RunID, ev.StepSeq, ev.Agent, ev.Scenario, []byte(data))
	return err
}
