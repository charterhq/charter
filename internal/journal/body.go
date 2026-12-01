package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrStepNotFound means the run has no step with that number.
var ErrStepNotFound = errors.New("step not found")

// Body is the body of a step as it was kept: masked and clipped. State is stored, expired (deleted
// after its days, Input and Output are nil) or none (bodies off, a run before the journal kept them,
// a kind of step without a body).
type Body struct {
	State           string  `json:"state"`
	Input           *string `json:"input"`
	Output          *string `json:"output"`
	InputBytes      int     `json:"input_bytes"`
	OutputBytes     int     `json:"output_bytes"`
	InputTruncated  bool    `json:"input_truncated"`
	OutputTruncated bool    `json:"output_truncated"`
}

// bodyState is the state of the body of a step by its flag and whether its row is there.
func bodyState(has, stored bool) string {
	switch {
	case stored:
		return "stored"
	case has:
		return "expired"
	}
	return "none"
}

// Body reads the body of step seq of run id and records who read it in the audit: a body may carry
// what people wrote to the agent.
func (j *Reader) Body(ctx context.Context, actor, id string, seq int64) (Body, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Body{}, ErrNotFound
	}
	var b Body
	err := j.read(ctx, func(tx pgx.Tx) error {
		var has, stored bool
		err := tx.QueryRow(ctx, `
			SELECT s.has_body, b.run_id IS NOT NULL, b.input, b.output, coalesce(b.input_bytes, 0), coalesce(b.output_bytes, 0),
			       coalesce(b.input_truncated, false), coalesce(b.output_truncated, false)
			FROM run_steps s LEFT JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq
			WHERE s.run_id = $1::uuid AND s.seq = $2`, id, seq).
			Scan(&has, &stored, &b.Input, &b.Output, &b.InputBytes, &b.OutputBytes, &b.InputTruncated, &b.OutputTruncated)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStepNotFound
		}
		b.State = bodyState(has, stored)
		return err
	})
	if err != nil {
		return Body{}, err
	}
	if err := j.audit(ctx, actor, "journal.body", id+"/"+strconv.FormatInt(seq, 10), map[string]string{"state": b.State}); err != nil {
		return Body{}, err
	}
	return b, nil
}

// audit records a read of the journal with the same columns the engine writes.
func (j *Reader) audit(ctx context.Context, actor, action, target string, details any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	actx, cancel := context.WithTimeout(ctx, j.opt.AcquireTimeout)
	defer cancel()
	conn, err := j.pool.Acquire(actx)
	if err != nil {
		if actx.Err() != nil && ctx.Err() == nil {
			return ErrUnavailable
		}
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `INSERT INTO audit (actor, action, target, details) VALUES ($1, $2, $3, $4)`,
		actor, action, target, raw); err != nil {
		return fmt.Errorf("audit of the read: %w", err)
	}
	return nil
}
