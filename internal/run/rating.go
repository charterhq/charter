package run

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	// ErrMessageNotFound: no message with this number in the conversation.
	ErrMessageNotFound = errors.New("message not found")
	// ErrNotRated: only an agent's answer with a run of its own is rated.
	ErrNotRated = errors.New("only an answer of the agent with its run is rated")
)

// Rating values: a thumb up, a thumb down; none takes the rating back.
const (
	RatingUp   = "up"
	RatingDown = "down"
)

// RateMessage records the rating a person gives an agent's answer in a conversation about an object:
// up, down or "" to take it back. Every rating is a new row of the history; the effective polarity of
// the run is counted again in the same transaction. It returns the person's rating and the effective
// polarity after the write.
func (e *Engine) RateMessage(ctx context.Context, objectID, convID string, seq int64, person, value string) (string, *string, error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return "", nil, err
	}
	if _, err := conversationOf(ctx, e.pool, o.ID, convID); err != nil {
		return "", nil, err
	}
	return e.rate(ctx, o.Agent, o.Connection, convID, seq, person, value)
}

func (e *Engine) rate(ctx context.Context, agent, connection, convID string, seq int64, person, value string) (string, *string, error) {
	var v *int16
	switch value {
	case RatingUp:
		v = new(int16)
		*v = 1
	case RatingDown:
		v = new(int16)
		*v = -1
	}
	var polarity *string
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var role string
		var runID *uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT role, run_id FROM conversation_messages
			WHERE agent = $1 AND connection = $2 AND conversation = $3 AND seq = $4`,
			agent, connection, convID, seq).Scan(&role, &runID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMessageNotFound
		}
		if err != nil {
			return err
		}
		if role != "agent" || runID == nil {
			return ErrNotRated
		}
		// first: the lock of the run, so ratings and results written at once leave the polarity right
		if _, err := tx.Exec(ctx, `SELECT 1 FROM runs WHERE id = $1 FOR UPDATE`, *runID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO run_ratings (run_id, person, value) VALUES ($1, $2, $3)`, *runID, person, v); err != nil {
			return err
		}
		if err := recomputeEffective(ctx, tx, *runID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT eff_polarity FROM runs WHERE id = $1`, *runID).Scan(&polarity)
	})
	if err != nil {
		return "", nil, err
	}
	return value, polarity, nil
}
