package run

import (
	"context"
	"encoding/json"
)

// The core masks secrets where text comes in: the envelope of a run (what a trigger or a person sent),
// the output of the model, the answer of an action and what people write into an object. What is
// stored, journaled, traced and sent to the model after that is built from masked text. The writes of
// runs, drafts, artifacts and the outbox mask again: a value read later is masked from then on.

// maskEnvelope returns the envelope with the secrets masked in every field.
func (e *Engine) maskEnvelope(ctx context.Context, env Envelope) Envelope {
	if e.mask == nil {
		return env
	}
	b, err := json.Marshal(env)
	if err != nil {
		return env
	}
	var out Envelope
	if err := json.Unmarshal(e.mask.In(ctx).JSON(b), &out); err != nil {
		return env
	}
	// Intake is not in JSON: who hands the run in is not text to mask, and a round trip would lose it.
	out.Intake, out.open = env.Intake, env.open
	return out
}

// maskMap returns m with the secrets masked in its keys and values.
func (e *Engine) maskMap(ctx context.Context, m map[string]any) map[string]any {
	if e.mask == nil || m == nil {
		return m
	}
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var out map[string]any
	if err := json.Unmarshal(e.mask.In(ctx).JSON(b), &out); err != nil {
		return m
	}
	return out
}
