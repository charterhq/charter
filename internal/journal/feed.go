package journal

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/google/uuid"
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
	Category    string     `json:"category"`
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
	// Owner is the username of the owner of the agent; the UI shows it to the platform
	Owner string `json:"owner"`
}

// runColumns read a Run from runs r, in the order of scanRun; the category takes the stuck runs.
func runColumns(q *query, stuck []string) string {
	return `
	r.id::text, r.received_at, r.started_at, r.finished_at, r.state, r.status, ` + categoryExpr(q, stuck) + `,
	r.agent, r.scenario, r.connection,
	r.trigger_type, r.model, (extract(epoch FROM r.finished_at - r.started_at) * 1000)::bigint, r.wait_ms,
	r.cost, r.cost_unknown, r.tokens_in, r.tokens_out, ` + errorExpr + `,
	r.object_id::text, r.envelope -> 'conversation' ->> 'id', r.outcome_id, r.outcome_polarity, r.outcome_source, r.eff_polarity,
	coalesce((SELECT c.username FROM agents a JOIN accounts c ON c.id = a.owner_id WHERE a.name = r.agent), '')`
}

func scanRun(row pgx.Row, extra ...any) (Run, error) {
	var r Run
	err := row.Scan(append([]any{&r.ID, &r.ReceivedAt, &r.StartedAt, &r.FinishedAt, &r.State, &r.Status, &r.Category, &r.Agent,
		&r.Scenario, &r.Connection, &r.Trigger, &r.Model, &r.DurationMS, &r.WaitMS, &r.Cost, &r.CostUnknown,
		&r.TokensIn, &r.TokensOut, &r.HasError, &r.ObjectID, &r.ConversationID, &r.Outcome, &r.OutcomePolarity, &r.OutcomeSource,
		&r.Polarity, &r.Owner}, extra...)...)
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

// liveWindow is the longest window a poll with since may watch.
const liveWindow = 24 * time.Hour

// FeedRequest is a page of the feed: the newest runs of the window first; Cursor continues after the
// last page, Since asks only for what changed after it (with the stuck runs of the window).
type FeedRequest struct {
	Filter Filter
	Limit  int
	Cursor string
	Since  *time.Time
}

// Feed reads a page of the feed: limit from 1 to 200.
func (j *Reader) feed(ctx context.Context, req FeedRequest) (Feed, error) {
	if req.Limit < 1 || req.Limit > 200 {
		return Feed{}, ErrBadLimit
	}
	if req.Since != nil && req.Cursor != "" {
		return Feed{}, bad("bad_cursor", "cursor goes without since")
	}
	if req.Since != nil && req.Filter.Window() > liveWindow {
		return Feed{}, bad("live_window", "live updates watch windows up to 24 hours")
	}
	var after *cursor
	if req.Cursor != "" {
		c, err := parseCursor(req.Cursor)
		if err != nil {
			return Feed{}, err
		}
		after = &c
	}
	f := Feed{Runs: []Run{}}
	err := j.read(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&f.AsOf); err != nil {
			return err
		}
		stuck, err := j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		q := &query{}
		cond := req.Filter.where(q, stuck, "")
		if after != nil {
			cond += " AND (r.received_at, r.id) < (" + q.arg(after.At) + ", " + q.arg(after.ID) + "::uuid)"
		}
		if req.Since != nil {
			cond += " AND (r.updated_at > " + q.arg(req.Since.Add(-sinceOverlap)) + " OR r.id = ANY(" + q.arg(stuck) + "::uuid[]))"
		}
		// the ids of the page from the covering index first, then the rows of those runs
		lim := q.arg(req.Limit + 1)
		cols := runColumns(q, stuck)
		rows, err := tx.Query(ctx, `
			WITH page AS (SELECT r.id FROM runs r WHERE `+cond+` ORDER BY r.received_at DESC, r.id DESC LIMIT `+lim+`::int)
			SELECT `+cols+` FROM page JOIN runs r ON r.id = page.id ORDER BY r.received_at DESC, r.id DESC`, q.args...)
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
		if err := rows.Err(); err != nil {
			return err
		}
		return j.labelRuns(ctx, tx, f.Runs)
	})
	if err != nil {
		return Feed{}, err
	}
	if len(f.Runs) > req.Limit {
		f.Runs = f.Runs[:req.Limit]
		last := f.Runs[len(f.Runs)-1]
		c := cursor{At: last.ReceivedAt, ID: last.ID}.String()
		f.NextCursor = &c
	}
	return f, nil
}

// cursor is the place of the last run of a page.
type cursor struct {
	At time.Time
	ID string
}

func (c cursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.At.UTC().Format(time.RFC3339Nano) + "|" + c.ID))
}

func parseCursor(s string) (cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, bad("bad_cursor", "the cursor is broken")
	}
	at, id, ok := strings.Cut(string(b), "|")
	t, terr := time.Parse(time.RFC3339Nano, at)
	if !ok || terr != nil || uuid.Validate(id) != nil {
		return cursor{}, bad("bad_cursor", "the cursor is broken")
	}
	return cursor{At: t, ID: id}, nil
}
