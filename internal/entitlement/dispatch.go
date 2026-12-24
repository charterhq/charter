package entitlement

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DispatchBatch is how many events a subscriber gets at most in one delivery.
const DispatchBatch = 500

// visible is the condition of an event a subscriber may get now: written by a transaction that
// committed before any open one began. A later commit with a smaller seq is never jumped over.
const visible = `e.xid < pg_snapshot_xmin(pg_current_snapshot())`

// Dispatch gives every subscriber the events after its cursor, one batch each, and moves the cursor
// past what it took. A subscriber that fails keeps its cursor and is tried again on the next call;
// one replica at a time serves a subscriber (its cursor row is locked, others skip it). A new
// subscriber starts at the head: it gets what happens from now on.
func Dispatch(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) error {
	var errs []error
	for _, s := range subs {
		if err := dispatchOne(ctx, pool, s); err != nil {
			errs = append(errs, err)
		}
	}
	if err := clean(ctx, pool, subs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func dispatchOne(ctx context.Context, pool *pgxpool.Pool, s Subscriber) error {
	if err := ensureCursor(ctx, pool, s.Name()); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cx string
	var cs int64
	err = tx.QueryRow(ctx, `SELECT xid::text, seq FROM action_subscribers WHERE name = $1 FOR UPDATE SKIP LOCKED`, s.Name()).Scan(&cx, &cs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another replica serves it now
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT e.seq, e.xid::text, e.key, e.org_id, e.action, e.actor_account, e.actor_token, e.agent,
			e.object_id, e.run_id, e.quantities, e.attrs, e.at
		FROM action_events e WHERE `+visible+` AND (e.xid, e.seq) > ($1::xid8, $2)
		ORDER BY e.xid, e.seq LIMIT $3`, cx, cs, DispatchBatch)
	if err != nil {
		return err
	}
	var events []Event
	lastX, lastS := cx, cs
	for rows.Next() {
		var ev Event
		var acc, obj, run *uuid.UUID
		var q, a []byte
		if err := rows.Scan(&lastS, &lastX, &ev.Key, &ev.Org, &ev.Action, &acc, &ev.Token, &ev.Agent, &obj, &run, &q, &a, &ev.At); err != nil {
			rows.Close()
			return err
		}
		if acc != nil {
			ev.Account = *acc
		}
		if obj != nil {
			ev.Object = *obj
		}
		if run != nil {
			ev.Run = *run
		}
		if err := json.Unmarshal(q, &ev.Quantities); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(a, &ev.Attrs); err != nil {
			rows.Close()
			return err
		}
		events = append(events, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	// a subscriber may take its time while the transaction is idle
	if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '5min'`); err != nil {
		return err
	}
	if derr := s.Deliver(ctx, events); derr != nil {
		if _, err := tx.Exec(ctx, `UPDATE action_subscribers SET last_error = $2, updated_at = now() WHERE name = $1`,
			s.Name(), derr.Error()); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return derr
	}
	if _, err := tx.Exec(ctx, `UPDATE action_subscribers SET xid = $2::xid8, seq = $3, last_error = '', updated_at = now() WHERE name = $1`,
		s.Name(), lastX, lastS); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// clean drops the events every configured subscriber has passed.
func clean(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) error {
	names := make([]string, len(subs))
	for i, s := range subs {
		names[i] = s.Name()
	}
	_, err := pool.Exec(ctx, `
		WITH low AS (SELECT xid, seq FROM action_subscribers WHERE name = ANY($1) ORDER BY xid, seq LIMIT 1)
		DELETE FROM action_events e USING low WHERE (e.xid, e.seq) <= (low.xid, low.seq)
		  AND (SELECT count(*) FROM action_subscribers WHERE name = ANY($1)) = cardinality($1)`, names)
	return err
}

// ensureCursor puts a subscriber seen for the first time at the head: it gets what happens from now.
func ensureCursor(ctx context.Context, pool *pgxpool.Pool, name string) error {
	_, err := pool.Exec(ctx, `INSERT INTO action_subscribers (name, xid, seq)
		SELECT $1, coalesce(max(e.xid), '0'), coalesce(max(e.seq), 0) FROM action_events e WHERE `+visible+`
		ON CONFLICT (name) DO NOTHING`, name)
	return err
}

// Prune is the start of the subscribers: a configured one without a cursor gets it at the head now, so
// it gets everything from the start of the core on. Nothing is deleted here: during a rolling start
// replicas may hold different lists of subscribers, and one that lacks a subscriber must not drop what
// the others still owe it. The cursor of a subscriber removed for good keeps its events; /v1/status
// shows it as lag, and the operator deletes its row in action_subscribers.
func Prune(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) error {
	for _, s := range subs {
		if err := ensureCursor(ctx, pool, s.Name()); err != nil {
			return err
		}
	}
	return nil
}

// Lag is how far a subscriber is behind: events not given yet, the age of the oldest, its last error.
type Lag struct {
	Name      string `json:"name"`
	Events    int64  `json:"lag_events"`
	Seconds   int64  `json:"lag_seconds"`
	LastError string `json:"last_error"`
	// Configured is false for a cursor whose subscriber is no longer in CHARTER_ACTION_SUBSCRIBERS
	Configured bool `json:"configured"`
}

// Lags are the lags of every subscriber with a cursor, configured or not.
func Lags(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) ([]Lag, error) {
	configured := make([]string, len(subs))
	for i, s := range subs {
		configured[i] = s.Name()
	}
	// every cursor, not only the configured ones: a subscriber removed from the list still holds its
	// events, and the operator should see it
	rows, err := pool.Query(ctx, `SELECT c.name, c.name = ANY($1), count(e.seq), min(e.at), coalesce(c.last_error, '')
		FROM action_subscribers c LEFT JOIN action_events e ON (e.xid, e.seq) > (c.xid, c.seq)
		GROUP BY c.name, c.last_error ORDER BY c.name`, configured)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Lag{}
	for rows.Next() {
		var l Lag
		var oldest *time.Time
		if err := rows.Scan(&l.Name, &l.Configured, &l.Events, &oldest, &l.LastError); err != nil {
			return nil, err
		}
		if oldest != nil {
			l.Seconds = int64(time.Since(*oldest).Seconds())
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
