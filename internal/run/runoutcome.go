package run

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Sources of a result, from the most trusted: what an action did, the stage an object moved to, what
// the agent said.
const (
	SourceAction     = "action"
	SourceTransition = "transition"
	SourceAgent      = "agent"
	SourceGather     = "gather" // nothing to work on was found, the model was not asked
)

var sourceRank = map[string]int{SourceAction: 3, SourceTransition: 2, SourceAgent: 1, SourceGather: 1}

// setOutcome records a result of a run in its history and makes it the current one unless a more
// trusted source set one already; at equal trust the last one wins. The run is locked first, so two
// results written at once leave the effective polarity right.
func setOutcome(ctx context.Context, tx pgx.Tx, runID uuid.UUID, o Outcome, source string) error {
	var cur *string
	if err := tx.QueryRow(ctx, `SELECT outcome_source FROM runs WHERE id = $1 FOR UPDATE`, runID).Scan(&cur); err != nil {
		return err
	}
	accepted := cur == nil || sourceRank[source] >= sourceRank[*cur]
	if _, err := tx.Exec(ctx, `INSERT INTO run_outcomes (run_id, outcome, polarity, source, accepted) VALUES ($1, $2, $3, $4, $5)`,
		runID, o.ID, o.Polarity, source, accepted); err != nil {
		return err
	}
	if !accepted {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE runs SET outcome_id = $2, outcome_polarity = $3, outcome_source = $4, outcome_at = clock_timestamp(), updated_at = now()
		WHERE id = $1`, runID, o.ID, o.Polarity, source); err != nil {
		return err
	}
	return recomputeEffective(ctx, tx, runID)
}

// recomputeEffective sets the effective polarity of a locked run: the last current rating of anybody
// (a person's current rating is their last row; taken back – none), else the polarity of its result.
func recomputeEffective(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE runs SET updated_at = now(), eff_polarity = coalesce(
		    (SELECT CASE WHEN cur.value = 1 THEN 'positive' ELSE 'negative' END
		     FROM (SELECT DISTINCT ON (person) id, value FROM run_ratings WHERE run_id = $1 ORDER BY person, id DESC) cur
		     WHERE cur.value IS NOT NULL ORDER BY cur.id DESC LIMIT 1),
		    outcome_polarity)
		WHERE id = $1`, runID)
	return err
}

// actionOutcome sets the result the scenario names for a successful action, or the result of the
// transition a successful action moved the object by.
func actionOutcome(ctx context.Context, tx pgx.Tx, r runRow) error {
	id, source := r.Scn.ActionOutcome, SourceAction
	if r.Scn.Transition != nil {
		id, source = r.Scn.Transition.Outcome, SourceTransition
	}
	if id == "" {
		return nil
	}
	o, ok := r.Scn.outcome(id)
	if !ok {
		return nil // the package checks this on load; a version stored before cannot name it
	}
	return setOutcome(ctx, tx, r.ID, o, source)
}

// OutcomeField is the field the model names the result of its run in. The core adds it to the output
// schema and takes it out of the output; a package cannot declare it.
const OutcomeField = "_charter_outcome"

// ObjectRoot says whether a schema describes an object: only there the core can add its field.
func ObjectRoot(schema json.RawMessage) bool {
	var s struct {
		Type any `json:"type"`
	}
	return json.Unmarshal(schema, &s) == nil && s.Type == "object"
}

// saysOutcome: the model of a run names its result. A transition has no model; an output that is not
// an object has no place for the field.
func (s Scenario) saysOutcome() bool {
	return len(s.Outcomes) > 0 && s.Transition == nil && ObjectRoot(s.OutputSchema)
}

// outcomeSchema is the output schema the model gets: the scenario's with the field of the result, an
// id of the scenario's results or null, required so the model always answers it.
func outcomeSchema(s Scenario) json.RawMessage {
	if !s.saysOutcome() {
		return s.OutputSchema
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(s.OutputSchema, &root) != nil {
		return s.OutputSchema
	}
	props := map[string]json.RawMessage{}
	if p, ok := root["properties"]; ok && json.Unmarshal(p, &props) != nil {
		return s.OutputSchema
	}
	var required []string
	if r, ok := root["required"]; ok && json.Unmarshal(r, &required) != nil {
		return s.OutputSchema
	}
	enum := make([]any, 0, len(s.Outcomes)+1)
	for _, o := range s.Outcomes {
		enum = append(enum, o.ID)
	}
	field, _ := json.Marshal(map[string]any{"type": []string{"string", "null"}, "enum": append(enum, nil),
		"description": "The result of this run, one of the ids in the instructions; null when none fits."})
	props[OutcomeField] = field
	root["properties"], _ = json.Marshal(props)
	root["required"], _ = json.Marshal(append(required, OutcomeField))
	out, err := json.Marshal(root)
	if err != nil {
		return s.OutputSchema
	}
	return out
}

// outcomeInstructions adds to the instructions a line for every result the model may name.
func outcomeInstructions(s Scenario, instructions string) string {
	if !s.saysOutcome() {
		return instructions
	}
	var b strings.Builder
	b.WriteString(instructions)
	b.WriteString("\n\nIn the field " + OutcomeField + " name what this run came to: one of the ids below, or null when none fits.\n")
	for _, o := range s.Outcomes {
		fmt.Fprintf(&b, "- %s: %s\n", o.ID, o.Label)
	}
	return b.String()
}

// takeOutcome takes the field of the result out of the output: the rest is the output of the run, the
// field is what the model said, nil for null or nothing. A value that is not a string is kept as JSON,
// so the recording stage warns about it.
// withOutcome puts the result the model named back into its output: the answer as the model gave it.
func withOutcome(output json.RawMessage, said *string) json.RawMessage {
	if said == nil {
		return output
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(output, &obj) != nil {
		return output
	}
	v := json.RawMessage(*said)
	if !json.Valid(v) || (len(*said) > 0 && (*said)[0] != '{' && (*said)[0] != '[') {
		v, _ = json.Marshal(*said)
	}
	obj[OutcomeField] = v
	b, err := json.Marshal(obj)
	if err != nil {
		return output
	}
	return b
}

func takeOutcome(s Scenario, output json.RawMessage) (json.RawMessage, *string) {
	if !s.saysOutcome() {
		return output, nil
	}
	obj := answered(output)
	if obj == nil {
		return output, nil
	}
	v, ok := obj[OutcomeField]
	if !ok {
		return output, nil
	}
	delete(obj, OutcomeField)
	rest, err := json.Marshal(obj)
	if err != nil {
		return output, nil
	}
	var said *string
	var str string
	switch {
	case string(v) == "null":
	case json.Unmarshal(v, &str) == nil:
		said = &str
	default:
		raw := string(v)
		said = &raw
	}
	return rest, said
}

// agentOutcome records what the model said the result was, when the run ended ok and the result is
// one of its scenario's; otherwise the run gets a warning and keeps no result from the words.
func (e *Engine) agentOutcome(ctx context.Context, tx pgx.Tx, r runRow, status string) error {
	if r.OutcomeSaid == nil {
		return nil
	}
	said := *r.OutcomeSaid
	warn := func(reason string) error {
		return e.writeEvent(ctx, tx, journalEvent{Kind: eventRunWarning, RunID: &r.ID, StepSeq: stageSeq(r), Agent: r.Agent, Scenario: r.Scenario,
			Data: map[string]any{"reason": reason, "outcome": said, "status": status}})
	}
	if status != StatusOK {
		return warn("outcome_not_ok")
	}
	o, ok := r.Scn.outcome(said)
	if !ok {
		return warn("outcome_unknown")
	}
	return setOutcome(ctx, tx, r.ID, o, SourceAgent)
}

// stageSeq is the row of the stage the run is in, for an event about it; nil without one.
func stageSeq(r runRow) *int64 {
	if r.StageSeq == 0 {
		return nil
	}
	return &r.StageSeq
}
