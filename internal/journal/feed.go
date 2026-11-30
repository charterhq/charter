package journal

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Run is a row of the feed.
type Run struct {
	ID          string     `json:"id"`
	ReceivedAt  time.Time  `json:"received_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	State       string     `json:"state"`
	Status      string     `json:"status"`
	Agent       string     `json:"agent"`
	Scenario    string     `json:"scenario"`
	Connection  string     `json:"connection"`
	Trigger     string     `json:"trigger"`
	Model       string     `json:"model"`
	DurationMS  *int64     `json:"duration_ms"`
	WaitMS      int64      `json:"wait_ms"`
	Cost        float64    `json:"cost"`
	CostUnknown bool       `json:"cost_unknown"`
	TokensIn    int64      `json:"tokens_in"`
	TokensOut   int64      `json:"tokens_out"`
	// the result of a run comes with S3a
	Outcome         *string `json:"outcome"`
	OutcomeLabel    *string `json:"outcome_label"`
	OutcomePolarity *string `json:"outcome_polarity"`
	OutcomeSource   *string `json:"outcome_source"`
	Polarity        *string `json:"polarity"`
	HasError        bool    `json:"has_error"`
	ObjectID        *string `json:"object_id"`
	ConversationID  *string `json:"conversation_id"`
}

// runColumns read a Run from runs r, in the order of scanRun.
const runColumns = `
	r.id::text, r.received_at, r.started_at, r.finished_at, r.state, r.status, r.agent, r.scenario, r.connection,
	r.trigger_type, r.model, (extract(epoch FROM r.finished_at - r.started_at) * 1000)::bigint, r.wait_ms,
	r.cost, r.cost_unknown, r.tokens_in, r.tokens_out,
	r.failed_steps > 0 OR (r.state = 'done' AND r.status NOT IN ('', 'ok')),
	r.object_id::text, r.envelope -> 'conversation' ->> 'id'`

func scanRun(row pgx.Row, extra ...any) (Run, error) {
	var r Run
	err := row.Scan(append([]any{&r.ID, &r.ReceivedAt, &r.StartedAt, &r.FinishedAt, &r.State, &r.Status, &r.Agent,
		&r.Scenario, &r.Connection, &r.Trigger, &r.Model, &r.DurationMS, &r.WaitMS, &r.Cost, &r.CostUnknown,
		&r.TokensIn, &r.TokensOut, &r.HasError, &r.ObjectID, &r.ConversationID}, extra...)...)
	if r.FinishedAt == nil {
		r.DurationMS = nil
	}
	return r, err
}

// Feed is the latest runs, newest first.
type Feed struct {
	Runs       []Run     `json:"runs"`
	NextCursor *string   `json:"next_cursor"`
	AsOf       time.Time `json:"as_of"`
}

// Feed reads the latest runs: limit from 1 to 200.
func (j *Reader) Feed(ctx context.Context, limit int) (Feed, error) {
	if limit < 1 || limit > 200 {
		return Feed{}, ErrBadLimit
	}
	f := Feed{Runs: []Run{}}
	err := j.read(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&f.AsOf); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+runColumns+` FROM runs r ORDER BY r.received_at DESC, r.id DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				return err
			}
			f.Runs = append(f.Runs, r)
		}
		return rows.Err()
	})
	return f, err
}
