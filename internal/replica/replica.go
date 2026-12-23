// Package replica keeps the row of a running core: what it is, whether it takes work, and until when it finishes
// what it has begun. Cores of two releases work on one database while one replaces the other.
package replica

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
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
	// Running is how much work the core has begun and not finished.
	Running func() int

	writes sync.WaitGroup // what may still write the row
	mu     sync.Mutex
	until  time.Time // when the core stops waiting for its work; zero while it takes work
}

// Run writes the row now and every Beat until ctx ends.
func (c *Core) Run(ctx context.Context) {
	c.writes.Add(1)
	defer c.writes.Done()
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
	c.mu.Lock()
	state, until := "running", (*time.Time)(nil)
	if !c.until.IsZero() {
		at := c.until
		state, until = Draining, &at
	}
	c.mu.Unlock()
	host, _ := os.Hostname()
	wctx, cancel := context.WithTimeout(tenant.System(ctx, tenant.Installation), writeTimeout)
	defer cancel()
	if _, err := c.Pool.Exec(wctx, `
		INSERT INTO core_replicas (id, host, version, schema, state, running, drain_until) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET state = $5, running = $6, drain_until = $7, seen_at = now()`,
		c.ID, host, c.Version, c.Schema, state, c.Running(), until); err != nil && ctx.Err() == nil {
		c.Log.Warn("the row of this core not written", "err", err)
	}
}

// Leave deletes the row: the core has ended, and so has Run.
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
