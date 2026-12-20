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

// Prune is the start of the subscribers: a configured one gets its cursor at the head now, so it gets
// everything from the start of the core on; the cursors of subscribers no longer configured are
// forgotten, so they hold no event back; without subscribers the outbox is dropped.
func Prune(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) error {
	names := make([]string, len(subs))
	for i, s := range subs {
		names[i] = s.Name()
		if err := ensureCursor(ctx, pool, s.Name()); err != nil {
			return err
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM action_subscribers WHERE NOT (name = ANY($1))`, names); err != nil {
		return err
	}
	if len(subs) == 0 {
		_, err := pool.Exec(ctx, `DELETE FROM action_events`)
		return err
	}
	return nil
}

// Lag is how far a subscriber is behind: events not given yet, the age of the oldest, its last error.
type Lag struct {
	Name      string `json:"name"`
	Events    int64  `json:"lag_events"`
	Seconds   int64  `json:"lag_seconds"`
	LastError string `json:"last_error"`
}

// Lags are the lags of the configured subscribers.
func Lags(ctx context.Context, pool *pgxpool.Pool, subs []Subscriber) ([]Lag, error) {
	out := []Lag{}
	for _, s := range subs {
		l := Lag{Name: s.Name()}
		var oldest *time.Time
		err := pool.QueryRow(ctx, `SELECT count(e.seq), min(e.at), coalesce(max(c.last_error), '')
			FROM action_subscribers c LEFT JOIN action_events e ON (e.xid, e.seq) > (c.xid, c.seq)
			WHERE c.name = $1`, s.Name()).Scan(&l.Events, &oldest, &l.LastError)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if oldest != nil {
			l.Seconds = int64(time.Since(*oldest).Seconds())
		}
		out = append(out, l)
	}
	return out, nil
}
