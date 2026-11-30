package run

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/driver"
)

// The writer of usage: a call of the model adds to the summary of its run once, when its row first
// leaves running – in the same statement, so a repeated close adds nothing. run_steps is locked
// before runs in every transaction.

// callArgs are the parameters shared by closing a call and inserting a closed one: $3 status,
// $4 error, $5 cost (NULL without a price), $6–$9 tokens, $10 model, $11 provider, $12 finish
// reason, $13 cost unknown, $14 the time of the driver (NULL – now()).
func callArgs(status, errText string, u driver.Usage, at time.Time) []any {
	var cost *float64
	if !u.CostUnknown {
		cost = &u.Cost
	}
	return []any{status, errText, cost, u.InputTokens, u.OutputTokens, u.CachedTokens, u.ReasoningTokens,
		u.Model, u.Provider, u.FinishReason, u.CostUnknown, atArg(at)}
}

const addCallToRun = `
	UPDATE runs SET tokens_in = tokens_in + $6, tokens_out = tokens_out + $7,
	       tokens_cached = tokens_cached + $8, tokens_reasoning = tokens_reasoning + $9,
	       cost = cost + coalesce($5, 0), cost_unknown = cost_unknown OR $13,
	       model = CASE WHEN $10 <> '' THEN $10 ELSE model END,
	       provider = CASE WHEN $11 <> '' THEN $11 ELSE provider END,
	       finish_reason = CASE WHEN $12 <> '' THEN $12 ELSE finish_reason END,
	       updated_at = now()`

// closeCall closes the open row of a call with its usage and adds the usage to the run.
func closeCall(ctx context.Context, q execer, runID uuid.UUID, seq int64, status, errText string, u driver.Usage, at time.Time) error {
	args := append([]any{runID, seq}, callArgs(status, errText, u, at)...)
	_, err := q.Exec(ctx, `
		WITH closed AS (
			UPDATE run_steps SET status = $3, error = $4, cost = $5, tokens_in = $6, tokens_out = $7, tokens_cached = $8,
			       tokens_reasoning = $9, model = nullif($10, ''), provider = nullif($11, ''),
			       finished_at = coalesce($14, now()), updated_at = now()
			WHERE run_id = $1 AND seq = $2 AND status = 'running' RETURNING 1)
		`+addCallToRun+`
		WHERE id = $1 AND EXISTS (SELECT 1 FROM closed)`, args...)
	return err
}

// insertClosedCall records a call that ended without a recorded start, under the open stage parent,
// and adds its usage to the run in the same statement. Under a closed stage it records nothing.
func insertClosedCall(ctx context.Context, q execer, runID uuid.UUID, parent int64, status, errText string, u driver.Usage, at time.Time) error {
	args := append([]any{runID, parent}, callArgs(status, errText, u, at)...)
	_, err := q.Exec(ctx, `
		WITH ins AS (
			INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, error, cost, tokens_in, tokens_out,
			                       tokens_cached, tokens_reasoning, model, provider, started_at, finished_at)
			SELECT p.run_id, p.state, p.attempt, p.entry, 'model_call', p.seq, $3, $4, $5, $6, $7, $8, $9,
			       nullif($10, ''), nullif($11, ''), coalesce($14, now()), coalesce($14, now())
			FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE
			RETURNING 1)
		`+addCallToRun+`
		WHERE id = $1 AND EXISTS (SELECT 1 FROM ins)`, args...)
	return err
}

// execer is a pool, a connection or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// atArg is the time of the driver for SQL: NULL when the driver did not stamp it.
func atArg(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}
