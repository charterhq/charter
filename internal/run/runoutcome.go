package run

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Sources of a result, from the most trusted: what an action did, the stage an object moved to, what
// the agent said.
const (
	SourceAction     = "action"
	SourceTransition = "transition"
	SourceAgent      = "agent"
)

var sourceRank = map[string]int{SourceAction: 3, SourceTransition: 2, SourceAgent: 1}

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

// recomputeEffective sets the effective polarity of a locked run: the polarity of its result. The
// ratings of people (a later slice) come before it.
func recomputeEffective(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE runs SET eff_polarity = outcome_polarity WHERE id = $1`, runID)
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
