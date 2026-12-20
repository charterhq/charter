package run_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

func limitOf(n int64, per entitlement.Per, period entitlement.Period) entitlement.Limit {
	return entitlement.Limit{N: n, Per: per, Period: period}
}

func denial(err error) *entitlement.Denied {
	var d *entitlement.Denied
	if errors.As(err, &d) {
		return d
	}
	return nil
}

// secondPool is another pool on the same database: two replicas of the core.
func secondPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.NewWithConfig(tenant.Background(), pool.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// A limit of agents (a gauge): the third agent of an owner is refused with the limit and what is used;
// a stopped agent still counts; a limit lowered below what exists deletes nothing and closes creation;
// agents of the service account (the builder) are the installation's and do not count.
func TestAgentsLimit(t *testing.T) {
	ctx := tenant.Background()
	pool := newDB(t)
	res := entitlementtest.NewResolver()
	pts := entitlement.NewPoints(res, nil)
	res.Limit("agents.create", limitOf(2, entitlement.PerOrg, ""))
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": advise}})
	apply := func(name string) error {
		_, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: name, Team: "t", OwnerID: people["alice"]}, "1.0.0", "s", "", pkg)
		return err
	}
	if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "shared", Team: "t"}, "1.0.0", "s", "", pkg); err != nil {
		t.Fatalf("an agent of the service account: %v", err)
	}
	for _, n := range []string{"a1", "a2"} {
		if err := apply(n); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO switches (agent, connection, state, changed_by) VALUES ('a1', '', 'off_owner', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if d := denial(apply("a3")); d == nil || d.Reason != "limit" || d.Limit != 2 || d.Used != 2 {
		t.Fatalf("a third agent: %+v", d)
	}
	res.Limit("agents.create", limitOf(1, entitlement.PerOrg, ""))
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM agents WHERE name IN ('a1', 'a2')`).Scan(&n)
	if n != 2 || denial(apply("a4")) == nil {
		t.Fatalf("a lowered limit: %d agents left, a new one allowed", n)
	}
	// a version of an agent that exists is not a new agent
	if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "a1", Team: "t", OwnerID: people["alice"]}, "1.0.1", "s", "", pkg); err != nil {
		t.Fatalf("a version of an existing agent: %v", err)
	}
}

// SC-003: actions at once over two replicas never pass a limit of 1 – runs (a meter) and agents (a gauge).
func TestLimitsUnderRace(t *testing.T) {
	ctx := tenant.Background()
	pool := newDB(t)
	applyAgent(t, pool, advise)
	other := secondPool(t, pool)
	res := entitlementtest.NewResolver()
	pts := entitlement.NewPoints(res, nil)
	res.Limit("runs.start", limitOf(1, entitlement.PerOrg, entitlement.Day))
	res.Limit("agents.create", limitOf(1, entitlement.PerOrg, ""))
	engines := make([]*run.Engine, 2)
	for i, p := range []*pgxpool.Pool{pool, other} {
		cfg := testConfig()
		cfg.Points = pts
		drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"s"}`}})
		e, err := run.New(p, drv, cfg)
		if err != nil {
			t.Fatal(err)
		}
		engines[i] = e
	}
	platform := &run.Intake{Scope: access.ForPlatform(people["alice"])}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": advise}})
	var mu sync.Mutex
	passed := map[string]int{}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			env := envelope(fmt.Sprintf("race-%d", i), fmt.Sprintf("o%d", i))
			env.Intake = platform
			_, _, err := engines[i%2].Accept(ctx, "alert-triage", "triage", env)
			if err != nil && denial(err) == nil {
				t.Errorf("accept: %v", err)
			}
			mu.Lock()
			if err == nil {
				passed["runs.start"]++
			}
			mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			p := []*pgxpool.Pool{pool, other}[i%2]
			_, err := registry.ApplySourceWith(ctx, p, pts, registry.Agent{Name: fmt.Sprintf("r%d", i), Team: "t", OwnerID: people["bob"]}, "1.0.0", "s", "", pkg)
			if err != nil && denial(err) == nil {
				t.Errorf("apply: %v", err)
			}
			mu.Lock()
			if err == nil {
				passed["agents.create"]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for name, n := range passed {
		if n != 1 {
			t.Errorf("%s: %d passed a limit of 1", name, n)
		}
	}
	if len(passed) != 2 {
		t.Errorf("passed: %v", passed)
	}
}

// models.tokens is counted after the fact: a run that started finishes and is counted, the next run
// of a spent window is refused before it starts.
func TestTokensLimit(t *testing.T) {
	ctx := tenant.Background()
	res := entitlementtest.NewResolver()
	res.Limit("models.tokens", limitOf(100, entitlement.PerOrg, entitlement.Day))
	eng, pool, _ := startEntitled(t, []string{`{"summary":"s"}`}, res)
	platform := &run.Intake{Scope: access.ForPlatform(people["alice"])}
	env := envelope("t1", "o1")
	env.Intake = platform
	if _, _, err := eng.Accept(ctx, "alert-triage", "triage", env); err != nil {
		t.Fatalf("a run within the window: %v", err)
	}
	// the stub model spends no tokens: the window is spent by what was counted, as a long run would
	pts := entitlement.NewPoints(res, nil)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := entitlement.Subject{Org: access.DefaultOrg, Agent: "alert-triage"}
	if err := pts.Record(ctx, tx, entitlement.ModelsTokens, s, 150); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	env = envelope("t2", "o2")
	env.Intake = platform
	if d := denial(func() error { _, _, err := eng.Accept(ctx, "alert-triage", "triage", env); return err }()); d == nil ||
		d.Entitlement != "models.tokens" || d.Used != 150 || d.Limit != 100 {
		t.Fatalf("a run of a spent window: %+v", d)
	}
}
