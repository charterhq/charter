package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/webhook"
)

// Outcomes of a started call.
const (
	OutcomeDone      = "done"
	OutcomeToolError = "tool_error"
	OutcomeNotSent   = "not_sent"
)

// StartedCall is a call of a function with side effects the model made in the loop (R6).
type StartedCall struct {
	ID           int64
	RunID, State string
	// StageSeq is the open row of the stage the call is made under; 0 – none is kept.
	StageSeq       int64
	Entry, Attempt int
	Server         string
	ServerFunction string
	Function       string
	ArgsFP, Args   string
	// Outcome is nil while unknown.
	Outcome *string
	Result  string
}

// StartedStore keeps started calls; a test swaps in one that fails.
type StartedStore interface {
	Start(ctx context.Context, c StartedCall) (int64, error)
	Finish(ctx context.Context, id int64, outcome, result string) error
	// Earlier returns the done call of the run and stage with the same function on the same server and
	// the same arguments, made in an earlier attempt or entry; nil when there is none.
	Earlier(ctx context.Context, c StartedCall) (*StartedCall, error)
	// Of lists the started calls of the run and stage.
	Of(ctx context.Context, runID, state string) ([]StartedCall, error)
}

// PGStarted is the started-call store in Postgres (tool_calls_started). It keeps the attempt negative: a release
// before the journal counted attempts by itself compares the column with the number of the queue, which comes again
// after a handover, and would take a call already made for one of its own attempt. No number of it is negative.
type PGStarted struct{ Pool *pgxpool.Pool }

func (p PGStarted) Start(ctx context.Context, c StartedCall) (int64, error) {
	var id int64
	err := p.Pool.QueryRow(ctx, `
		WITH acting AS (`+webhook.Acting+`)
		INSERT INTO tool_calls_started (run_id, state, entry, attempt, server, server_function, function, args_fp, args)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9
		WHERE $10::bigint = 0 OR EXISTS (SELECT 1 FROM run_steps WHERE run_id = $1 AND seq = $10 AND status = 'running' FOR SHARE) RETURNING id`,
		c.RunID, c.State, c.Entry, -c.Attempt, c.Server, c.ServerFunction, c.Function, c.ArgsFP, c.Args, c.StageSeq).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("the stage of the call is closed: the step is of another core, or the run was stopped")
	}
	return id, err
}

func (p PGStarted) Finish(ctx context.Context, id int64, outcome, result string) error {
	_, err := p.Pool.Exec(ctx, `UPDATE tool_calls_started SET outcome = $2, result = $3, finished_at = now() WHERE id = $1`, id, outcome, result)
	return err
}

func (p PGStarted) Earlier(ctx context.Context, c StartedCall) (*StartedCall, error) {
	var out StartedCall
	err := p.Pool.QueryRow(ctx, `
		SELECT id, coalesce(result, '') FROM tool_calls_started
		WHERE run_id = $1 AND state = $2 AND server = $3 AND server_function = $4 AND args_fp = $5 AND outcome = 'done'
		  AND NOT (entry = $6 AND attempt = $7)
		ORDER BY id LIMIT 1`, c.RunID, c.State, c.Server, c.ServerFunction, c.ArgsFP, c.Entry, -c.Attempt).Scan(&out.ID, &out.Result)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &out, err
}

func (p PGStarted) Of(ctx context.Context, runID, state string) ([]StartedCall, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT id, entry, attempt, server, server_function, function, args_fp, args, outcome, coalesce(result, '')
		FROM tool_calls_started WHERE run_id = $1 AND state = $2 ORDER BY id`, runID, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StartedCall
	for rows.Next() {
		c := StartedCall{RunID: runID, State: state}
		if err := rows.Scan(&c.ID, &c.Entry, &c.Attempt, &c.Server, &c.ServerFunction, &c.Function, &c.ArgsFP, &c.Args, &c.Outcome, &c.Result); err != nil {
			return nil, err
		}
		c.Attempt = max(c.Attempt, -c.Attempt)
		out = append(out, c)
	}
	return out, rows.Err()
}

// argsFP is the sha256 of the canonical JSON of the arguments: keys sorted, no spaces.
func argsFP(args json.RawMessage) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	canon := []byte(args)
	if len(bytes.TrimSpace(args)) == 0 {
		canon = []byte("{}")
	} else if dec.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			canon = b
		}
	}
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Unknown returns a call of the run and stage whose outcome is unknown (the process stopped in the
// middle of it); nil when there is none. The engine fails the run before the model is called again.
func (g *Guard) Unknown(ctx context.Context, runID, state string) (*StartedCall, error) {
	if g.cfg.Started == nil {
		return nil, nil
	}
	calls, err := g.cfg.Started.Of(ctx, runID, state)
	if err != nil {
		return nil, err
	}
	for _, c := range calls {
		if c.Outcome == nil {
			return &c, nil
		}
	}
	return nil, nil
}

// Done returns the calls of the run and stage that were done or answered with an error, for the block
// "already done" of the next attempt.
func (g *Guard) Done(ctx context.Context, runID, state string) ([]StartedCall, error) {
	if g.cfg.Started == nil {
		return nil, nil
	}
	calls, err := g.cfg.Started.Of(ctx, runID, state)
	if err != nil {
		return nil, err
	}
	var out []StartedCall
	for _, c := range calls {
		if c.Outcome != nil && (*c.Outcome == OutcomeDone || *c.Outcome == OutcomeToolError) {
			out = append(out, c)
		}
	}
	return out, nil
}
