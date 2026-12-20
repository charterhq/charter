package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

type runUsage struct {
	In, Out             int64
	ToolCalls           int
	Cost                float64
	CostUnknown         bool
	Model, Provider, FR string
}

func usageOf(t *testing.T, pool *pgxpool.Pool, id string) runUsage {
	t.Helper()
	var u runUsage
	if err := pool.QueryRow(tenant.Background(), `
		SELECT tokens_in, tokens_out, tool_calls, cost, cost_unknown, model, provider, finish_reason FROM runs WHERE id = $1`, id).
		Scan(&u.In, &u.Out, &u.ToolCalls, &u.Cost, &u.CostUnknown, &u.Model, &u.Provider, &u.FR); err != nil {
		t.Fatal(err)
	}
	return u
}

func eventsOf(t *testing.T, pool *pgxpool.Pool, id, kind string) []json.RawMessage {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `SELECT data FROM journal_events WHERE run_id = $1 AND kind = $2 ORDER BY id`, id, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var d json.RawMessage
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func usageRun(t *testing.T, model *stub.Model, hook func(pool *pgxpool.Pool)) (*pgxpool.Pool, string, *stub.Journal) {
	t.Helper()
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, j := stub.Set(model)
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if hook != nil {
		run.SetBeforeCallClose(eng, func() { hook(pool) })
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	return pool, id, j
}

// The usage of a running run grows with each call; a failed call keeps the model of the one before.
func TestUsageGrowsPerCall(t *testing.T) {
	first := driver.Usage{InputTokens: 10, OutputTokens: 2, Cost: 0.5, Model: "m1", Provider: "p1", FinishReason: "tool_calls"}
	var before []int64
	total := driver.Usage{InputTokens: 10, OutputTokens: 2, Cost: 0.5}
	pool, id, _ := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Usage: &total,
		Steps: [][]driver.StepEvent{cat(call("1", first, ""), call("2", driver.Usage{}, "gateway down"))}},
		func(pool *pgxpool.Pool) {
			var in int64
			_ = pool.QueryRow(tenant.Background(), `SELECT tokens_in FROM runs`).Scan(&in)
			before = append(before, in)
		})
	if fmt.Sprint(before) != "[0 10]" {
		t.Fatalf("tokens of the run before each close %v", before)
	}
	u := usageOf(t, pool, id)
	if u.In != 10 || u.Cost != 0.5 || u.Model != "m1" || u.Provider != "p1" || u.FR != "tool_calls" {
		t.Fatalf("usage %+v", u)
	}
	if evs := eventsOf(t, pool, id, "usage.reconciled"); len(evs) != 0 {
		t.Fatalf("reconciled %s", evs)
	}
}

// A call that ends without a start adds its usage once: the total of the driver adds nothing more.
// A write after the stage closed adds nothing and opens nothing.
func TestClosedCallCountsOnce(t *testing.T) {
	u := driver.Usage{InputTokens: 7, OutputTokens: 1, Cost: 0.25}
	pool, id, _ := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Usage: &u,
		Steps: [][]driver.StepEvent{{{Kind: driver.ModelCallEnded, ID: "m", Call: &driver.ModelCall{Usage: u}}}}}, nil)
	got := usageOf(t, pool, id)
	if got.In != 7 || got.Cost != 0.25 {
		t.Fatalf("usage %+v", got)
	}
	if evs := eventsOf(t, pool, id, "usage.reconciled"); len(evs) != 0 {
		t.Fatalf("reconciled %s", evs)
	}
	var parent, callSeq int64
	if err := pool.QueryRow(tenant.Background(), `
		SELECT parent_seq, seq FROM run_steps WHERE run_id = $1 AND kind = 'model_call'`, id).Scan(&parent, &callSeq); err != nil {
		t.Fatal(err)
	}
	if err := run.LateWrites(tenant.Background(), pool, uuid.MustParse(id), parent, callSeq, u); err != nil {
		t.Fatal(err)
	}
	if after := usageOf(t, pool, id); after != got {
		t.Fatalf("a late write changed the usage: %+v, was %+v", after, got)
	}
	var steps int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind <> 'stage'`, id).Scan(&steps)
	if steps != 3 { // the call, the delivery and its message
		t.Fatalf("%d steps after late writes", steps)
	}
}

// The driver reports more than the calls it told of: the difference goes to the run with an event.
func TestUsageReconciled(t *testing.T) {
	call1 := driver.Usage{InputTokens: 10, Cost: 0.5}
	total := driver.Usage{InputTokens: 30, OutputTokens: 4, Cost: 1, ToolCalls: 2, ToolErrors: 1, Model: "m", Provider: "p", FinishReason: "stop"}
	pool, id, j := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Usage: &total,
		Steps: [][]driver.StepEvent{call("1", call1, "")}}, nil)
	got := usageOf(t, pool, id)
	if got.In != 30 || got.Out != 4 || got.Cost != 1 || got.ToolCalls != 2 || got.Model != "m" {
		t.Fatalf("usage %+v", got)
	}
	evs := eventsOf(t, pool, id, "usage.reconciled")
	if len(evs) != 1 || !same(evs[0], `{"input_tokens": 20, "output_tokens": 4, "cost": 0.5}`) {
		t.Fatalf("reconciled %s", evs)
	}
	waitFor(t, "record", func() bool { return j.Count() == 1 })
	var rec map[string]any
	_ = json.Unmarshal(j.Records[0], &rec)
	if rec["agentic.usage.cost"] != 1.0 || rec["gen_ai.usage.input_tokens"] != 30.0 {
		t.Fatalf("record cost %v tokens %v", rec["agentic.usage.cost"], rec["gen_ai.usage.input_tokens"])
	}
}

// A call without a price makes the cost of the run unknown: null in the record.
func TestCostUnknown(t *testing.T) {
	u := driver.Usage{InputTokens: 10, CostUnknown: true}
	pool, id, j := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Usage: &u,
		Steps: [][]driver.StepEvent{call("1", u, "")}}, nil)
	if got := usageOf(t, pool, id); !got.CostUnknown {
		t.Fatalf("usage %+v", got)
	}
	var cost *float64
	_ = pool.QueryRow(tenant.Background(), `SELECT cost FROM run_steps WHERE run_id = $1 AND kind = 'model_call'`, id).Scan(&cost)
	if cost != nil {
		t.Fatalf("cost of a call without a price %v", *cost)
	}
	waitFor(t, "record", func() bool { return j.Count() == 1 })
	var rec map[string]any
	_ = json.Unmarshal(j.Records[0], &rec)
	if v, ok := rec["agentic.usage.cost"]; !ok || v != nil {
		t.Fatalf("record cost %v", v)
	}
}

// Without events the attempt gets one call from the total of the driver.
func TestFallbackCall(t *testing.T) {
	pool, id, _ := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}, nil)
	var n int
	var in int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*), coalesce(sum(tokens_in), 0) FROM run_steps WHERE run_id = $1 AND kind = 'model_call'`, id).Scan(&n, &in)
	if n != 1 || in != 100 {
		t.Fatalf("fallback calls %d, tokens %d", n, in)
	}
	if got := usageOf(t, pool, id); got.In != 100 || got.Model != "stub" {
		t.Fatalf("usage %+v", got)
	}
}

// A failed attempt pays for what it consumed; one that consumed nothing records no call.
func TestUsageOfFailedAttempts(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		u := driver.Usage{InputTokens: 50, Cost: 0.1}
		pool, id, _ := usageRun(t, &stub.Model{Usage: &u, Errors: []error{fmt.Errorf("%w: too big", driver.ErrRejected)}}, nil)
		if _, status := runState(t, pool, id); status != run.StatusFailed {
			t.Fatalf("status %q", status)
		}
		if got := usageOf(t, pool, id); got.In != 50 || got.Cost != 0.1 {
			t.Fatalf("usage %+v", got)
		}
		var status string
		_ = pool.QueryRow(tenant.Background(), `SELECT status FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = 'model'`, id).Scan(&status)
		if status != "failed" {
			t.Fatalf("model stage %q", status)
		}
	})
	t.Run("out of attempts", func(t *testing.T) {
		u := driver.Usage{InputTokens: 10}
		down := errors.New("down")
		pool, id, _ := usageRun(t, &stub.Model{Usage: &u, Errors: []error{down, down, down, down, down}}, nil)
		if _, status := runState(t, pool, id); status != run.StatusFailed {
			t.Fatalf("status %q", status)
		}
		if got := usageOf(t, pool, id); got.In != 50 {
			t.Fatalf("usage of five attempts %+v", got)
		}
		var calls int
		_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'model_call' AND status = 'failed'`, id).Scan(&calls)
		if calls != 5 {
			t.Fatalf("failed calls %d", calls)
		}
	})
	t.Run("nothing consumed", func(t *testing.T) {
		pool, id, _ := usageRun(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Usage: &driver.Usage{},
			Errors: []error{errors.New("down")}}, nil)
		var calls int
		_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'model_call' AND status = 'failed'`, id).Scan(&calls)
		if calls != 0 {
			t.Fatalf("failed calls %d", calls)
		}
	})
}

// A model that is not configured consumed nothing: no call, no settlement.
func TestUsageNotConfigured(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(nil)
	drv.Model = driver.NotConfiguredModel{Missing: []string{"CHARTER_MODEL_URL"}}
	eng := startWith(t, pool, drv, nil)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	var n int
	_ = pool.QueryRow(tenant.Background(), `
		SELECT (SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'model_call') +
		       (SELECT count(*) FROM journal_events WHERE run_id = $1)`, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d calls and events", n)
	}
	if got := usageOf(t, pool, id); got != (runUsage{}) {
		t.Fatalf("usage %+v", got)
	}
}
