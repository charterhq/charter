package run_test

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// startHooked starts an engine whose writes of steps go through the hook.
func startHooked(t *testing.T, pool *pgxpool.Pool, model *stub.Model, log *warnings, hook func(context.Context) error) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(model)
	cfg := testConfig()
	cfg.Logger = slog.New(log)
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	run.SetStepWriteHook(eng, hook)
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng
}

func dropped(t *testing.T, pool *pgxpool.Pool, id string) (events, count int) {
	t.Helper()
	if err := pool.QueryRow(tenant.Background(), `
		SELECT count(*), coalesce(sum((data->>'count')::int), 0) FROM journal_events WHERE run_id = $1 AND kind = 'step.dropped'`,
		id).Scan(&events, &count); err != nil {
		t.Fatal(err)
	}
	return events, count
}

// A write of a step that fails stops the writes of the attempt: the run goes on as usual, what was
// not written is one step.dropped event with the count, written when the stage ends.
func TestStepWriteFails(t *testing.T) {
	u := driver.Usage{InputTokens: 1}
	steps := cat(call("1", u, ""), tool("1", "a.b", ""), tool("2", "a.b", ""), call("2", u, ""))
	// written before the failure: nothing when the first write fails; the start of the first call
	// when the second does (it is left open and interrupted when the stage ends)
	for name, c := range map[string]struct{ failAt, written, dropped int32 }{"first write": {1, 0, 4}, "second write": {2, 1, 3}} {
		failAt := c.failAt
		t.Run(name, func(t *testing.T) {
			pool := newDB(t)
			applyAgent(t, pool, advise)
			var calls, after atomic.Int32
			log := &warnings{}
			model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{steps}}
			eng := startHooked(t, pool, model, log, func(ctx context.Context) error {
				n := calls.Add(1)
				if n == failAt {
					return context.DeadlineExceeded
				}
				if n > failAt {
					after.Add(1)
				}
				return nil
			})
			start := time.Now()
			id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
			if status := waitDone(t, pool, id); status != run.StatusOK {
				t.Fatalf("status %q", status)
			}
			if d := time.Since(start); d > 4*time.Second {
				t.Fatalf("the run took %v", d)
			}
			// the model stage writes nothing after the failure; the delivery is a new attempt of its own stage
			var modelSteps int
			_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind IN ('model_call', 'tool_call')`, id).Scan(&modelSteps)
			if modelSteps != int(c.written) {
				t.Fatalf("%d steps of the model written, want %d", modelSteps, c.written)
			}
			if events, count := dropped(t, pool, id); events != 1 || count != int(c.dropped) {
				t.Fatalf("step.dropped: %d events, count %d; want one of %d", events, count, c.dropped)
			}
			if log.count("journal: steps of the attempt are not written") != 1 {
				t.Fatalf("warnings %v", log.msgs)
			}
		})
	}
}

// A run records at most 10 000 steps; the rest of a stage is one steps.truncated event with their count and cost.
func TestStepsLimit(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{})
	idle, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	id, _, _ := idle.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	exec(t, pool, `INSERT INTO run_steps (run_id, state, attempt, kind, parent_seq, status, started_at, finished_at)
		SELECT run_id, state, 1, 'tool_call', seq, 'ok', now(), now() FROM run_steps, generate_series(1, 9999) WHERE run_id = $1`, id)

	u := driver.Usage{InputTokens: 5, Cost: 0.125}
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{cat(call("1", u, ""), call("2", u, ""), call("3", u, ""))}}
	startEngine(t, pool, model)
	waitDone(t, pool, id)
	var steps int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind <> 'stage'`, id).Scan(&steps)
	if steps != 10000 {
		t.Fatalf("%d steps recorded", steps)
	}
	var n, count int
	var cost float64
	if err := pool.QueryRow(ctx, `
		SELECT count(*), coalesce(sum((data->>'count')::int), 0), coalesce(sum((data->>'cost')::float8), 0)
		FROM journal_events WHERE run_id = $1 AND kind = 'steps.truncated'`, id).Scan(&n, &count, &cost); err != nil {
		t.Fatal(err)
	}
	// one event per stage over the limit: two calls of the model, then the delivery
	if n != 2 || count != 3 || cost != 0.25 {
		t.Fatalf("steps.truncated: %d events, count %d, cost %v", n, count, cost)
	}
}
