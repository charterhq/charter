package run_test

import (
	"context"
	"fmt"
	"os"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
)

// queryCounter counts the queries a pool sends: the cost of Accept in round trips.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// acceptCost measures Accept alone: the engine is not started, so no worker competes with the calls.
// It returns the p50 and p95 of one call and the queries one call sends.
func acceptCost(t *testing.T, calls int) (p50, p95 time.Duration, queries float64) {
	t.Helper()
	base := newDB(t)
	applyAgent(t, base, advise)
	cfg := base.Config().Copy()
	counter := &queryCounter{}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	eng, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := range 50 { // warm the pool and the plans
		if _, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("warm-%d", i), "w")); err != nil {
			t.Fatal(err)
		}
	}
	counter.n.Store(0)
	took := make([]time.Duration, calls)
	for i := range calls {
		start := time.Now()
		if _, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("b-%d", i), fmt.Sprintf("o%d", i))); err != nil {
			t.Fatal(err)
		}
		took[i] = time.Since(start)
	}
	queries = float64(counter.n.Load()) / float64(calls)
	sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
	return took[calls/2], took[calls*95/100], queries
}

// The cost of Accept for 021 (SC-005): action points without subscribers and limits add no query and
// at most 1 ms to p95. ACCEPT_CALLS sets the number of calls (2000 by default).
//
//	CHARTER_BENCH=1 CHARTER_TEST_DATABASE_URL=... go test -run TestAcceptBench -v ./internal/run
func TestAcceptBench(t *testing.T) {
	if os.Getenv("CHARTER_BENCH") == "" {
		t.Skip("CHARTER_BENCH is not set")
	}
	calls := 2000
	if v := os.Getenv("ACCEPT_CALLS"); v != "" {
		if _, err := fmt.Sscan(v, &calls); err != nil {
			t.Fatal(err)
		}
	}
	p50, p95, queries := acceptCost(t, calls)
	t.Logf("accept: calls=%d p50=%s p95=%s queries/call=%.2f", calls, p50, p95, queries)
}
