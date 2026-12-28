package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// startOrgs starts an engine of the open build with the organizations in memory and a store that sets
// the state of the default organization.
func startOrgs(t *testing.T, outputs []string) (*run.Engine, *pgxpool.Pool, *stub.Channel, *entitlement.Points, func(entitlement.State, string)) {
	t.Helper()
	pool := newDB(t)
	applyAgent(t, pool, act)
	orgs, err := entitlement.NewOrgs(tenant.Background(), pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	pts := entitlement.NewPoints(entitlement.OSS{}, nil).WithOrgs(orgs)
	st := &entitlement.OverrideStore{Pool: pool, Orgs: orgs}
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
	set := func(s entitlement.State, reason string) {
		t.Helper()
		if err := st.SetState(tenant.Background(), access.DefaultOrg, audit.Actor{Name: "test"}, s, reason); err != nil {
			t.Fatal(err)
		}
	}
	return eng, pool, ch, pts, set
}

func orgDenied(err error) bool {
	var d *entitlement.Denied
	return errors.As(err, &d) && d.Reason == "org_state"
}

// approvalOf waits for the approval request of a run and returns its wait and fingerprint.
func approvalOf(t *testing.T, ch *stub.Channel) (string, string) {
	t.Helper()
	var wait, fp string
	waitFor(t, "approval request", func() bool {
		r, ok := ch.LastApproval()
		wait, fp = r.WaitID, r.Fingerprint
		return ok
	})
	return wait, fp
}

// T075 of spec 021: read_only holds like a pause – a new run by the API is refused with org_state, a
// launch without a caller ends suspended, a publication is refused; a begun run lives on and its wait
// is decided.
func TestOrgReadOnly(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, ch, _, set := startOrgs(t, []string{`{"summary":"Disk full"}`, `{"summary":"again"}`})
	begun, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "o1"))
	if err != nil {
		t.Fatal(err)
	}
	wait, fp := approvalOf(t, ch)

	set(entitlement.ReadOnly, "audit week")
	env := envelope("d2", "o2")
	env.Intake = &run.Intake{Scope: access.ForAdmin(people["alice"])}
	if _, _, err := eng.Accept(ctx, "alert-triage", "triage", env); !orgDenied(err) {
		t.Fatalf("a new run by the API: %v", err)
	}
	held, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d3", "o3"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, held); status != run.StatusSuspended {
		t.Fatalf("a launch without a caller: %s", status)
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": act}})
	if _, err := registry.ApplySourceWith(ctx, pool, nil, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.1", "s", "", pkg); err != nil {
		t.Fatalf("points-less apply is not held: %v", err)
	}

	// the begun run is decided and finishes
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatalf("a decision in a read only organization: %v", err)
	}
	if status := waitDone(t, pool, begun); status != run.StatusOK {
		t.Fatalf("the begun run: %s", status)
	}
}

// A publication through the points of a read only organization is refused with org_state.
func TestOrgReadOnlyPublication(t *testing.T) {
	ctx := tenant.Background()
	_, pool, _, pts, set := startOrgs(t, nil)
	set(entitlement.ReadOnly, "audit week")
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": act}})
	if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.1", "s", "", pkg); !orgDenied(err) {
		t.Fatalf("a publication: %v", err)
	}
	set(entitlement.Active, "")
	if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.1", "s", "", pkg); err != nil {
		t.Fatalf("back to active: %v", err)
	}
}

// T076 of spec 021: stopped holds like an off – the open wait is closed with the reason in the
// journal; back to active, a new run goes through.
func TestOrgStopped(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, ch, _, set := startOrgs(t, []string{`{"summary":"Disk full"}`, `{"summary":"again"}`})
	begun, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "o1"))
	if err != nil {
		t.Fatal(err)
	}
	wait, fp := approvalOf(t, ch)

	// stopped before the leader cut anything: an approval does not act, the wait closes
	set(entitlement.Stopped, "unpaid")
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); !errors.Is(err, run.ErrSuspended) {
		t.Fatalf("an approval in a stopped organization: %v", err)
	}
	if n, err := eng.StopOrg(ctx, access.DefaultOrg, "unpaid"); err != nil || n != 0 {
		t.Fatalf("stop after the wait closed: %d %v", n, err)
	}
	if status := waitDone(t, pool, begun); status != run.StatusSuspended {
		t.Fatalf("the begun run: %s", status)
	}
	var why string
	if err := pool.QueryRow(ctx, `SELECT coalesce(error, '') FROM runs WHERE id = $1`, begun).Scan(&why); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(why, "off_organization: unpaid") {
		t.Fatalf("the reason in the journal: %q", why)
	}

	set(entitlement.Active, "")
	next, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "o2"))
	if err != nil {
		t.Fatal(err)
	}
	// the open wait, not the state: a run turns approving one step before its wait is written
	waitFor(t, "the next run asks for approval", func() bool {
		var open bool
		_ = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM waits WHERE run_id = $1 AND state = 'open')`, next).Scan(&open)
		return open
	})
	// the stop of the leader closes an open wait with the reason
	set(entitlement.Stopped, "unpaid again")
	if n, err := eng.StopOrg(ctx, access.DefaultOrg, "unpaid again"); err != nil || n != 1 {
		t.Fatalf("stop: %d %v", n, err)
	}
	if status := waitDone(t, pool, next); status != run.StatusSuspended {
		t.Fatalf("the run cut by the stop: %s", status)
	}
	if err := pool.QueryRow(ctx, `SELECT coalesce(error, '') FROM runs WHERE id = $1`, next).Scan(&why); err != nil || !strings.Contains(why, "organization stopped: unpaid again") {
		t.Fatalf("the reason of the stop: %q %v", why, err)
	}
}
