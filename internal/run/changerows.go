package run

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
)

// changeRow is a step of the plan of a run as it is stored: what the rules see of it and what the change is.
type changeRow struct {
	PlanStep
	Draft       uuid.UUID
	Function    string
	Action      json.RawMessage
	Fingerprint string
	// Access is the connection of the owner it goes by, Bound what was decided about it; empty – it goes another way.
	Access *string
	Bound  any
	// Shown are the names of values people would see as numbers, by argument.
	Shown map[string]string
	// Refs are the values Action lacks yet; filled: some were put in since the row was read.
	Refs   []driver.LaterValue
	filled bool
	// Called: it was marked as sent.
	Called bool
	// stored is where the row says the step is; what was read out of it is in State.
	stored StepState
}

const (
	confirmNone   = "none"
	confirmPerson = "person"
)

// changeID is the id of the row of a step: every attempt and every core make the same one.
func changeID(runID uuid.UUID, step string) uuid.UUID {
	return uuid.NewSHA1(runID, []byte("change/"+step))
}

// planOf are the steps as the rules see them. They are copies: savePlan writes what the rules made of them.
func planOf(rows []changeRow) []PlanStep {
	out := make([]PlanStep, len(rows))
	for i, r := range rows {
		out[i] = r.PlanStep
	}
	return out
}

// writePlan writes the steps of a run once: another attempt, or a core that wrote them first, changes nothing.
func writePlan(ctx context.Context, tx pgx.Tx, runID uuid.UUID, initiator string, rows []changeRow) error {
	var written []uuid.UUID
	for i, r := range rows {
		confirm := confirmNone
		if r.Ask {
			confirm = confirmPerson
		}
		needs, err := json.Marshal(r.Needs)
		if err != nil {
			return err
		}
		action := r.Action
		if len(action) == 0 {
			action = json.RawMessage(`null`) // left out: there is nothing to do it with
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO drafts (id, run_id, step, idx, function, action, fingerprint, initiator, confirm, important, needs, state, reason, detail, access_id, bound, refs)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
			ON CONFLICT DO NOTHING`, changeID(runID, r.ID), runID, r.ID, i, r.Function, []byte(action), r.Fingerprint, initiator, confirm, r.Important,
			needs, string(r.State), r.Reason, r.Detail, r.Access, r.Bound, refsJSON(r.Refs))
		if err != nil {
			return fmt.Errorf("step %s: %w", r.ID, err)
		}
		if tag.RowsAffected() > 0 {
			written = append(written, changeID(runID, r.ID))
		}
		rows[i].stored = r.State // savePlan writes only what moves after this
	}
	return stepsEnded(ctx, tx, written)
}

// eventAction says what became of a step: {"id", "function", "state", "reason"}. Neither what it sent nor what it got is
// in it, so there is nothing to mask.
const eventAction = "run.action"

// stepsEnded writes the events of those of the steps that have ended. It is called once for a step: when it ends.
func stepsEnded(ctx context.Context, tx pgx.Tx, steps []uuid.UUID) error {
	if len(steps) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO journal_events (kind, run_id, agent, scenario, data)
		SELECT $2, r.id, r.agent, r.scenario, jsonb_build_object('id', coalesce(d.step, $3), 'function', coalesce(d.function, ''), 'state', d.state, 'reason', coalesce(d.reason, ''))
		FROM drafts d JOIN runs r ON r.id = d.run_id WHERE d.id = ANY($1) AND d.state NOT IN ('planned', 'waiting') ORDER BY d.idx`, steps, eventAction, SingleAction)
	return err
}

// readPlan reads the steps of a run in their order; none – no plan is written yet. past: the attempt that marked a step
// is over, so one marked without an end has an unknown outcome. Whoever only looks at a run says false.
//
// A core of an earlier release writes no step: its row is the only step of the scenario, and where that one stands is
// read from what it did. Of a list of several it could do nothing, so its row there says nothing.
func readPlan(ctx context.Context, q Querier, runID uuid.UUID, scn Scenario, past bool) ([]changeRow, error) {
	rows, err := q.Query(ctx, `
		SELECT id, coalesce(step, ''), coalesce(function, ''), coalesce(sent, action), fingerprint, coalesce(confirm, ''), coalesce(important, false),
		       coalesce(needs, 'null'::jsonb), coalesce(state, ''), coalesce(reason, ''), coalesce(detail, ''), approved_kind, access_id::text, bound,
		       called_at IS NOT NULL, result IS NOT NULL, shown, CASE WHEN sent IS NULL THEN refs END
		FROM drafts WHERE run_id = $1 AND (step IS NULL OR step NOT LIKE '`+loopStep+`%') ORDER BY step IS NULL DESC, idx, created_at DESC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []changeRow
	for rows.Next() {
		var r changeRow
		var confirm, state, kind string
		var needs, bound []byte
		var answered bool
		if err := rows.Scan(&r.Draft, &r.ID, &r.Function, &r.Action, &r.Fingerprint, &confirm, &r.Important, &needs, &state, &r.Reason, &r.Detail,
			&kind, &r.Access, &bound, &r.Called, &answered, &r.Shown, &r.Refs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(needs, &r.Needs); err != nil {
			return nil, err
		}
		if bound != nil {
			r.Bound = json.RawMessage(bound)
		}
		r.State, r.Ask, r.Approved = StepState(state), confirm == confirmPerson, kind != ""
		r.stored = r.State
		earlier := r.ID == ""
		if earlier {
			steps := scn.Changes()
			if len(steps) != 1 {
				// it took the list for a function there is not (ActionList): nothing of it went anywhere
				continue
			}
			r.ID, r.Function, r.Ask, r.State = steps[0].ID, steps[0].Function, steps[0].Ask, StepPlanned
		}
		if r.open() && r.Called {
			switch {
			case answered:
				r.State = StepDone
			case past:
				r.State = StepUnknown
			}
		}
		out = append(out, r)
		if earlier {
			break // the plan a new core wrote beside it is of the same step
		}
	}
	return out, rows.Err()
}

// savePlan writes where the steps are now, only those that moved.
func savePlan(ctx context.Context, tx pgx.Tx, rows []changeRow, now []PlanStep) error {
	var moved []uuid.UUID
	for i, s := range now {
		if was := rows[i]; was.stored == s.State && was.Reason == s.Reason && was.Detail == s.Detail {
			continue
		}
		// a step that ended stays as it ended
		tag, err := tx.Exec(ctx, `UPDATE drafts SET state = $2, reason = $3, detail = $4 WHERE id = $1 AND (coalesce(state, 'planned') IN ('planned', 'waiting') OR state = $2)`,
			rows[i].Draft, string(s.State), s.Reason, s.Detail)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("step %s has ended already", s.ID)
		}
		moved = append(moved, rows[i].Draft)
	}
	return stepsEnded(ctx, tx, moved)
}
