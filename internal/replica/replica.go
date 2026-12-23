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
	Pool   *pgxpool.Pool
	Log    *slog.Logger

	writes  sync.WaitGroup // what may still write the row
	mu      sync.Mutex
	running func() int // nil while the core starts
	until   time.Time  // when the core stops waiting for its work; zero while it takes work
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
	if err := c.put(tenant.System(ctx, tenant.Installation), c.Pool); err != nil && ctx.Err() == nil {
		c.Log.Warn("the row of this core not written", "err", err)
	}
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
		INSERT INTO core_replicas (id, host, version, schema, state, running, drain_until) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET state = $5, running = $6, drain_until = $7, seen_at = now()`,
		c.ID, host, c.Version, c.Schema, state, running, until)
	return err
}

// Leave deletes the row: the core has ended, and so has the context of Keep.
func (c *Core) Leave() {
	c.writes.Wait()
	ctx, cancel := context.WithTimeout(tenant.System(context.Background(), tenant.Installation), writeTimeout)
	defer cancel()
	if _, err := c.Pool.Exec(ctx, `DELETE FROM core_replicas WHERE id = $1`, c.ID); err != nil {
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
