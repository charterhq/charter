package testdb

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Counter counts the queries of the pools that trace through it: a test of "the number of queries
// does not grow with the number of agents" reads N before and after a call. Batches and COPY are not
// counted (pgx traces them apart); a transaction counts its BEGIN and COMMIT.
type Counter struct {
	n   atomic.Int64
	mu  sync.Mutex
	sql []string
}

// TraceQueryStart counts a query and keeps its text.
func (c *Counter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	c.sql = append(c.sql, d.SQL)
	c.mu.Unlock()
	c.n.Add(1)
	return ctx
}

// SQL are the texts of the queries after mark, cut to 120 characters each: what a failed count shows.
func (c *Counter) SQL(mark int64) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, q := range c.sql[mark:] {
		q = strings.Join(strings.Fields(q), " ")
		if len(q) > 120 {
			q = q[:120]
		}
		out = append(out, q)
	}
	return out
}

// TraceQueryEnd does nothing.
func (c *Counter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// N is the number of queries so far.
func (c *Counter) N() int64 { return c.n.Load() }

// Since is the number of queries after mark (a value of N taken before).
func (c *Counter) Since(mark int64) int64 { return c.n.Load() - mark }

// Counted opens another pool on the database of pool whose queries c counts; the test gives it to the
// code under test (the main pool, the pool of the journal, or both with one Counter).
func Counted(t *testing.T, pool *pgxpool.Pool, c *Counter) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = pool.Config().MaxConns
	cfg.ConnConfig.Tracer = c
	counted, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(counted.Close)
	return counted
}
