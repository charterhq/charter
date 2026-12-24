// Package replica keeps the row of a running core: what it is, whether it takes work, and until when it finishes
// what it has begun. Cores of two releases work on one database while one replaces the other.
package replica

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
)

const (
	// Beat is how often a core says it is there.
	Beat = 10 * time.Second
	// LostAfter is how long a core is silent before it counts as gone.
	LostAfter = time.Minute
	// writeTimeout bounds one write of the row.
	writeTimeout = 5 * time.Second
	// maxGap is the longest pause between two written beats of a core that was there all the time: it misses one.
	maxGap = 25 * time.Second
	// watchEvery is how often a core looks for lost ones.
	watchEvery = 15 * time.Second
)

// What a core that takes no requests says about itself (GET /readyz).
const (
	Starting            = "starting"
	Draining            = "draining"
	DatabaseUnavailable = "database_unavailable"
)

// Core is this process in the table of cores.
type Core struct {
	ID, Version string
	// Schema is the last migration the core knows.
	Schema int64
	// Pool is of the core alone: were it the one of the steps, a core with every connection at work would look lost.
	Pool *pgxpool.Pool
	// Spare writes a beat Pool could not: a server out of connections lets no new one in, while those of the steps
	// go on. Nil – none.
	Spare *pgxpool.Pool
	Log   *slog.Logger

	writes  sync.WaitGroup // what may still write the row
	mu      sync.Mutex
	running func() int // nil while the core starts
	until   time.Time  // when the core stops waiting for its work; zero while it takes work
	// since is when the beats began to come without a gap, last is the last one written
	since, last time.Time
}

// Count says how much work the core has begun and not finished, from now on.
func (c *Core) Count(running func() int) {
	c.mu.Lock()
	c.running = running
	c.mu.Unlock()
}

// Join writes the row for the first time, with the connection that holds the lock of the schema (db.Enter): a
// release that removes what this core uses sees it from now on. Keep goes on from there.
func (c *Core) Join(ctx context.Context, conn *pgx.Conn) error {
	if err := c.put(ctx, conn); err != nil {
		return fmt.Errorf("write the row of this core: %w", err)
	}
	return nil
}

// Keep writes the row now and every Beat until ctx ends.
func (c *Core) Keep(ctx context.Context) { c.writes.Go(func() { c.keep(ctx) }) }

func (c *Core) keep(ctx context.Context) {
	t := time.NewTicker(Beat)
	defer t.Stop()
	for {
		c.write(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Drain says the core takes no more work and gives what is left away at until.
func (c *Core) Drain(ctx context.Context, until time.Time) {
	c.mu.Lock()
	c.until = until
	c.mu.Unlock()
	c.writes.Go(func() { c.write(ctx) }) // the core stops taking work now, however slow the database is
}

// Why is why the core takes no requests; "" – it takes them.
func (c *Core) Why() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until.IsZero() {
		return ""
	}
	return Draining
}

func (c *Core) write(ctx context.Context) {
	ctx = tenant.System(ctx, tenant.Installation)
	err := c.put(ctx, c.Pool)
	if err != nil && c.Spare != nil {
		err = c.put(ctx, c.Spare)
	}
	if err != nil && ctx.Err() == nil {
		c.Log.Warn("the row of this core not written", "err", err)
	} else if err == nil {
		c.beaten(time.Now())
	}
}

// beaten remembers a written beat; one after a gap starts the count again.
func (c *Core) beaten(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last.IsZero() || at.Sub(c.last) > maxGap {
		c.since = at
	}
	c.last = at
}

// steady says the core may judge others: its own beats came for LostAfter without a gap. After an outage of the
// database, or awake after a long sleep, it would take everybody for lost.
func (c *Core) steady(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.last.IsZero() && now.Sub(c.last) <= maxGap && now.Sub(c.since) >= LostAfter
}

// Watch looks for lost cores until ctx ends: take gets those whose work may be taken over, awake is called instead
// while the core may have been silent itself.
func (c *Core) Watch(ctx context.Context, take func(ctx context.Context, lost []string), awake func(ctx context.Context)) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !c.steady(time.Now()) {
			awake(ctx)
			continue
		}
		lost, err := c.Lost(ctx)
		if err != nil {
			if ctx.Err() == nil {
				c.Log.Warn("lost cores not read", "err", err)
			}
			continue
		}
		take(ctx, lost)
	}
}

// Lost are the cores silent for LostAfter that let go of a step another one took. A core of a release that does not
// is left alone: it may be alive and make a change a second time.
func (c *Core) Lost(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(tenant.System(ctx, tenant.Installation), writeTimeout)
	defer cancel()
	rows, err := c.Pool.Query(ctx, `SELECT id FROM core_replicas WHERE hands_over AND id <> $1 AND seen_at < now() - $2 * interval '1 second' ORDER BY seen_at`,
		c.ID, LostAfter.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (c *Core) put(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) error {
	c.mu.Lock()
	state, until, running := "running", (*time.Time)(nil), 0
	if !c.until.IsZero() {
		at := c.until
		state, until = Draining, &at
	}
	count := c.running
	c.mu.Unlock()
	if count != nil {
		running = count()
	}
	host, _ := os.Hostname()
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	_, err := db.Exec(ctx, `
		INSERT INTO core_replicas (id, host, version, schema, state, running, drain_until, hands_over) VALUES ($1, $2, $3, $4, $5, $6, $7, true)
		ON CONFLICT (id) DO UPDATE SET state = $5, running = $6, drain_until = $7, seen_at = now()`,
		c.ID, host, c.Version, c.Schema, state, running, until)
	return err
}

// Leave deletes the row: the core has ended, and so has the context of Keep. With a job the queue still counts as its
// own the row stays and grows old: that is how the others learn to take the job over.
func (c *Core) Leave() {
	c.writes.Wait()
	ctx, cancel := context.WithTimeout(tenant.System(context.Background(), tenant.Installation), writeTimeout)
	defer cancel()
	if _, err := c.Pool.Exec(ctx, `DELETE FROM core_replicas WHERE id = $1
		AND NOT EXISTS (SELECT 1 FROM river_job WHERE state = 'running' AND attempted_by[cardinality(attempted_by)] = $1)`, c.ID); err != nil {
		c.Log.Warn("the row of this core not deleted", "err", err)
	}
}

// View is a core as the status of the installation shows it.
type View struct {
	ID         string     `json:"id"`
	Host       string     `json:"host"`
	Version    string     `json:"version"`
	Schema     int64      `json:"schema"`
	State      string     `json:"state"`
	Running    int        `json:"running"`
	DrainUntil *time.Time `json:"drain_until,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	SeenAt     time.Time  `json:"seen_at"`
	// Lost says the core was silent for LostAfter: it ended without a word.
	Lost bool `json:"lost"`
}

// List are the cores of the installation, the latest started first.
func List(ctx context.Context, pool *pgxpool.Pool) ([]View, error) {
	rows, err := pool.Query(tenant.System(ctx, tenant.Installation), `
		SELECT id, host, version, schema, state, running, drain_until, started_at, seen_at, seen_at < now() - $1 * interval '1 second'
		FROM core_replicas ORDER BY started_at DESC, id`, LostAfter.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[View])
}

// Older are the cores at work, also those that finish theirs, that do not know migration schema; none before the
// table of cores.
func Older(ctx context.Context, conn *pgx.Conn, schema int64) ([]View, error) {
	var there bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('core_replicas') IS NOT NULL`).Scan(&there); err != nil || !there {
		return nil, err
	}
	rows, err := conn.Query(ctx, `
		SELECT id, host, version, schema, state, running, drain_until, started_at, seen_at, false
		FROM core_replicas WHERE schema < $1 AND seen_at >= now() - $2 * interval '1 second' ORDER BY started_at, id`, schema, LostAfter.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[View])
}

// Gate answers while the core starts – alive, not ready – and passes everything on once it is open.
type Gate struct {
	mu   sync.RWMutex
	next http.Handler
}

// Open lets requests through to h.
func (g *Gate) Open(h http.Handler) {
	g.mu.Lock()
	g.next = h
	g.mu.Unlock()
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.RLock()
	next := g.next
	g.mu.RUnlock()
	switch {
	case next != nil:
		next.ServeHTTP(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		_, _ = w.Write([]byte("ok"))
	default:
		w.Header().Set("Retry-After", "2")
		http.Error(w, Starting, http.StatusServiceUnavailable)
	}
}
