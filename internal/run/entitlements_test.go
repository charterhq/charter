package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// startEntitled starts an engine whose action points ask res.
func startEntitled(t *testing.T, outputs []string, res *entitlementtest.Resolver) (*run.Engine, *pgxpool.Pool, *stub.Channel) {
	t.Helper()
	pool := newDB(t)
	applyAgent(t, pool, act)
	pts := entitlement.NewPoints(res, nil)
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: outputs})
	cfg := testConfig()
	cfg.Points = pts
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng, pool, ch
}

func isDenied(err error, name string) bool {
	var d *entitlement.Denied
	return errors.As(err, &d) && d.Entitlement == name
}

// SC-001 of spec 021: every name of the registry can be turned off by the resolver alone, and the
// action it guards is refused; names outside this package are covered where their action lives.
func TestEveryEntitlementCanBeTurnedOff(t *testing.T) {
	ctx := tenant.Background()
	platform := &run.Intake{Scope: access.ForPlatform(people["alice"])}
	rows := map[string]func(t *testing.T, res *entitlementtest.Resolver){
		"runs.start": func(t *testing.T, res *entitlementtest.Resolver) {
			eng, pool, _ := startEntitled(t, []string{`{"summary":"s"}`}, res)
			res.Disable("runs.start")
			env := envelope("d1", "o1")
			env.Intake = platform
			if _, _, err := eng.Accept(ctx, "alert-triage", "triage", env); !isDenied(err, "runs.start") {
				t.Fatalf("a caller of the API: %v", err)
			}
			// a launch without a caller: kept, suspended at the filter, the refusal in the journal
			id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "o2"))
			if err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, id); status != run.StatusSuspended {
				t.Fatalf("a schedule's run: %s", status)
			}
		},
		"models.tokens": func(t *testing.T, res *entitlementtest.Resolver) {
			eng, _, _ := startEntitled(t, nil, res)
			res.Limit("models.tokens", entitlement.Limit{N: 0, Period: entitlement.Day, Per: entitlement.PerOrg})
			env := envelope("d1", "o1")
			env.Intake = platform
			if _, _, err := eng.Accept(ctx, "alert-triage", "triage", env); !isDenied(err, "models.tokens") {
				t.Fatalf("tokens at zero: %v", err)
			}
		},
		"waits.create": func(t *testing.T, res *entitlementtest.Resolver) {
			eng, pool, ch := startEntitled(t, []string{`{"summary":"Disk full"}`}, res)
			res.Disable("waits.create")
			id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "o1"))
			if err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, id); status != run.StatusSuspended {
				t.Fatalf("a run that would ask people: %s", status)
			}
			if _, asked := ch.LastApproval(); asked {
				t.Fatal("people were asked")
			}
		},
		"agents.create": func(t *testing.T, res *entitlementtest.Resolver) {
			pool := newDB(t)
			pts := entitlement.NewPoints(res, nil)
			res.Disable("agents.create")
			pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": advise}})
			if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "fresh", Team: "t"}, "1.0.0", "s", "", pkg); !isDenied(err, "agents.create") {
				t.Fatalf("a new agent: %v", err)
			}
			var n int
			_ = pool.QueryRow(ctx, `SELECT count(*) FROM agents WHERE name = 'fresh'`).Scan(&n)
			if n != 0 {
				t.Fatal("the refused agent was written")
			}
			// an existing agent takes a version: agents.create is about new agents only
			applyAgent(t, pool, advise)
			if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.1", "s", "", pkg); err != nil {
				t.Fatalf("a version of an existing agent: %v", err)
			}
		},
		"agents.publish": func(t *testing.T, res *entitlementtest.Resolver) {
			pool := newDB(t)
			applyAgent(t, pool, advise)
			pts := entitlement.NewPoints(res, nil)
			res.Disable("agents.publish")
			pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": advise}})
			if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.1", "s", "", pkg); !isDenied(err, "agents.publish") {
				t.Fatalf("a version: %v", err)
			}
		},
		"tools.call":  nil, // internal/tools: TestToolsCallEntitlement
		"members.add": nil, // internal/api: TestMembersAddRefusesLogin
	}
	for _, n := range entitlement.Names() {
		row, ok := rows[n.String()]
		if !ok {
			t.Errorf("%s has no row: say which action it turns off", n)
			continue
		}
		if row == nil {
			continue
		}
		t.Run(n.String(), func(t *testing.T) { row(t, entitlementtest.NewResolver()) })
	}
}

// Plan order of reasons: a switch comes before a limit, so runs.start turned off is the reason even
// when the window of tokens is spent too.
func TestStartSwitchBeforeTokenLimit(t *testing.T) {
	ctx := tenant.Background()
	res := entitlementtest.NewResolver()
	eng, _, _ := startEntitled(t, nil, res)
	res.Disable("runs.start")
	res.Limit("models.tokens", entitlement.Limit{N: 0, Period: entitlement.Day, Per: entitlement.PerOrg})
	env := envelope("o1", "o1")
	env.Intake = &run.Intake{Scope: access.ForPlatform(people["alice"])}
	_, _, err := eng.Accept(ctx, "alert-triage", "triage", env)
	var d *entitlement.Denied
	if !errors.As(err, &d) || d.Entitlement != "runs.start" || d.Reason != "disabled" {
		t.Fatalf("the reason: %+v %v", d, err)
	}
}
