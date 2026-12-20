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
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// queryCounter counts the queries a pool sends: the cost of Accept in round trips.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// acceptCost measures Accept alone: the engine is not started, so no worker competes with the calls.
// It returns the p50 and p95 of one call, the queries one call sends on average and the median of the
// queries of one call: the average takes in the noise of the pool (a new connection), the median not.
func acceptCost(t *testing.T, ctx context.Context, calls int, points *entitlement.Points) (p50, p95 time.Duration, queries float64, median int64) {
	t.Helper()
	base := newDB(t)
	applyAgent(t, base, advise)
	pcfg := base.Config().Copy()
	counter := &queryCounter{}
	pcfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), pcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	cfg := testConfig()
	cfg.Points = points
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 { // warm the pool and the plans
		if _, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("warm-%d", i), "w")); err != nil {
			t.Fatal(err)
		}
	}
	counter.n.Store(0)
	took := make([]time.Duration, calls)
	each := make([]int64, calls)
	for i := range calls {
		before := counter.n.Load()
		start := time.Now()
		if _, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("b-%d", i), fmt.Sprintf("o%d", i))); err != nil {
			t.Fatal(err)
		}
		took[i] = time.Since(start)
		each[i] = counter.n.Load() - before
	}
	queries = float64(counter.n.Load()) / float64(calls)
	sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
	sort.Slice(each, func(i, j int) bool { return each[i] < each[j] })
	return took[calls/2], took[calls*95/100], queries, each[calls/2]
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
	// without a label, as a schedule or a test calls it (the database takes the only organization),
	// and in the organization of the caller, as a request of the API does (spec 022)
	for _, c := range []struct {
		name string
		ctx  context.Context
	}{{"unlabeled", context.Background()}, {"labeled", tenant.With(context.Background(), tenant.DefaultOrg)}} {
		p50, p95, queries, median := acceptCost(t, c.ctx, calls, nil)
		t.Logf("accept %s: calls=%d p50=%s p95=%s queries/call=%.2f median=%d", c.name, calls, p50, p95, queries, median)
	}
}

// SC-005 of spec 021: the action points of the open build without subscribers add no query to Accept.
func TestAcceptOverheadOfOpenPoints(t *testing.T) {
	_, p95a, avgA, before := acceptCost(t, context.Background(), 300, nil)
	_, p95b, avgB, after := acceptCost(t, context.Background(), 300, entitlement.NewPoints(entitlement.OSS{}, nil))
	t.Logf("p95 without points %s, with the open points %s; queries on average %.2f and %.2f", p95a, p95b, avgA, avgB)
	// the median of one call: the average moves with the pool (a new connection sends its own queries,
	// a loaded runner of CI opens more of them), the median of a call only with what Accept sends
	if after != before {
		t.Fatalf("queries of one Accept: %d without points, %d with the open points", before, after)
	}
}
