package run

import (
	"context"
	"github.com/charterhq/charter/internal/entitlement"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	sql, args := closeCallSQL(runID, seq, status, errText, u, at)
	_, err := q.Exec(ctx, sql, args...)
	return err
}

func closeCallSQL(runID uuid.UUID, seq int64, status, errText string, u driver.Usage, at time.Time) (string, []any) {
	return `
		WITH closed AS (
			UPDATE run_steps SET status = $3, error = $4, cost = $5, tokens_in = $6, tokens_out = $7, tokens_cached = $8,
			       tokens_reasoning = $9, model = nullif($10, ''), provider = nullif($11, ''),
			       finished_at = coalesce($14, now()), updated_at = now()
			WHERE run_id = $1 AND seq = $2 AND status = 'running' RETURNING 1)
		` + addCallToRun + `
		WHERE id = $1 AND EXISTS (SELECT 1 FROM closed)`, append([]any{runID, seq}, callArgs(status, errText, u, at)...)
}

// insertClosedCall records a call that ended without a recorded start, under the open stage parent,
// and adds its usage to the run in the same statement. Under a closed stage it records nothing.
func insertClosedCall(ctx context.Context, q execer, runID uuid.UUID, parent int64, status, errText string, u driver.Usage, at time.Time) error {
	sql, args := insertClosedCallSQL(runID, parent, status, errText, u, at)
	_, err := q.Exec(ctx, sql, args...)
	return err
}

func insertClosedCallSQL(runID uuid.UUID, parent int64, status, errText string, u driver.Usage, at time.Time) (string, []any) {
	return `
		WITH ins AS (
			INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, error, cost, tokens_in, tokens_out,
			                       tokens_cached, tokens_reasoning, model, provider, started_at, finished_at)
			SELECT p.run_id, p.state, p.attempt, p.entry, 'model_call', p.seq, $3, $4, $5, $6, $7, $8, $9,
			       nullif($10, ''), nullif($11, ''), coalesce($14, now()), coalesce($14, now())
			FROM run_steps p WHERE p.run_id = $1 AND p.seq = $2 AND p.status = 'running' FOR SHARE
			RETURNING 1)
		` + addCallToRun + `
		WHERE id = $1 AND EXISTS (SELECT 1 FROM ins)`, append([]any{runID, parent}, callArgs(status, errText, u, at)...)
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

// stepError is an error of the model step with what the attempt consumed: the run pays for the calls
// of a failed attempt too.
type stepError struct {
	err   error
	usage driver.Usage
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// usageDiff is what the driver reported beyond the recorded calls, by field.
type usageDiff struct {
	InputTokens     int     `json:"input_tokens,omitempty"`
	OutputTokens    int     `json:"output_tokens,omitempty"`
	CachedTokens    int     `json:"cached_tokens,omitempty"`
	ReasoningTokens int     `json:"reasoning_tokens,omitempty"`
	Cost            float64 `json:"cost,omitempty"`
}

// reconcile settles the usage of an attempt of the model stage against the total of the driver, in
// the transaction that ends the stage: the row of the stage is locked first, so a late write of a
// call either committed before and is in the sum, or waits and then finds the stage closed. Steps
// still open are interrupted; without any event of a call the attempt gets one call from the total;
// what the driver reported beyond the recorded calls is added to the run, with a usage.reconciled
// event. The counts of tools, the model, the provider and the finish reason come from the total.
func (e *Engine) reconcile(ctx context.Context, tx pgx.Tx, r runRow, w *stepWriter, total driver.Usage, callErr error) error {
	stage := r.StageSeq
	if _, err := tx.Exec(ctx, `SELECT 1 FROM run_steps WHERE run_id = $1 AND seq = $2 FOR UPDATE`, r.ID, stage); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE run_steps SET status = 'interrupted', finished_at = now(), updated_at = now()
		WHERE run_id = $1 AND parent_seq = $2 AND status = 'running'`, r.ID, stage); err != nil {
		return err
	}
	consumed := total.InputTokens+total.OutputTokens+total.CachedTokens+total.ReasoningTokens > 0 || total.Cost > 0
	if !w.hadCalls() && (callErr == nil || consumed) {
		status, errText := stepOK, ""
		if callErr != nil {
			status, errText = stepFailed, e.mask.In(ctx).String(callErr.Error())
		}
		call := total
		call.ToolCalls, call.ToolErrors = 0, 0
		if err := insertClosedCall(ctx, tx, r.ID, stage, status, errText, call, time.Time{}); err != nil {
			return err
		}
	}
	// what the recorded calls sum to, the difference by field, added to the run – one statement
	var d usageDiff
	if err := tx.QueryRow(ctx, `
		WITH rec AS (
			SELECT coalesce(sum(tokens_in), 0) AS ti, coalesce(sum(tokens_out), 0) AS tout, coalesce(sum(tokens_cached), 0) AS tc,
			       coalesce(sum(tokens_reasoning), 0) AS tr, coalesce(sum(cost), 0) AS c
			FROM run_steps WHERE run_id = $1 AND parent_seq = $13 AND kind = 'model_call'),
		d AS (
			SELECT greatest(0, $2 - ti)::int AS ti, greatest(0, $3 - tout)::int AS tout, greatest(0, $4 - tc)::int AS tc,
			       greatest(0, $5 - tr)::int AS tr, CASE WHEN $6 - c > 1e-12 THEN $6 - c ELSE 0 END AS c FROM rec)
		UPDATE runs SET tokens_in = tokens_in + d.ti, tokens_out = tokens_out + d.tout, tokens_cached = tokens_cached + d.tc,
		       tokens_reasoning = tokens_reasoning + d.tr, cost = cost + d.c, cost_unknown = cost_unknown OR $7,
		       tool_calls = tool_calls + $8, tool_errors = tool_errors + $9, model_calls = model_calls + $14,
		       model = CASE WHEN $10 <> '' THEN $10 ELSE model END,
		       provider = CASE WHEN $11 <> '' THEN $11 ELSE provider END,
		       finish_reason = CASE WHEN $12 <> '' THEN $12 ELSE finish_reason END,
		       updated_at = now()
		FROM d WHERE id = $1
		RETURNING d.ti, d.tout, d.tc, d.tr, d.c`, r.ID, total.InputTokens, total.OutputTokens, total.CachedTokens, total.ReasoningTokens,
		total.Cost, total.CostUnknown, total.ToolCalls, total.ToolErrors, total.Model, total.Provider, total.FinishReason, stage, total.ModelCalls).
		Scan(&d.InputTokens, &d.OutputTokens, &d.CachedTokens, &d.ReasoningTokens, &d.Cost); err != nil {
		return err
	}
	// models.tokens counts the tokens of the stage after the fact: the next run checks the window
	if e.points.Checks() {
		s := entitlement.Subject{Org: r.Org, Account: r.Owner, Admin: r.OwnerAdmin, Agent: r.Agent}
		if err := e.points.Record(ctx, tx, entitlement.ModelsTokens, s, int64(total.InputTokens+total.OutputTokens)); err != nil {
			return err
		}
	}
	if total.Estimated {
		if err := e.writeEvent(ctx, tx, journalEvent{Kind: eventEstimated, RunID: &r.ID, StepSeq: &stage, Agent: r.Agent, Scenario: r.Scenario}); err != nil {
			return err
		}
	}
	if d != (usageDiff{}) {
		if err := e.emitReconciled(ctx, tx, r, stage, d); err != nil {
			return err
		}
		return e.writeEvent(ctx, tx, journalEvent{Kind: eventUsageReconciled, RunID: &r.ID, StepSeq: &stage,
			Agent: r.Agent, Scenario: r.Scenario, Data: d})
	}
	return nil
}
