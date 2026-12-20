package entitlement_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// withOverrides are points over res and the organizations of a fresh database, with a store that
// writes overrides of the default organization.
func withOverrides(t *testing.T, res entitlement.Resolver) (*entitlement.Points, *entitlement.OverrideStore, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	orgs, err := entitlement.NewOrgs(tenant.Background(), pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	return entitlement.NewPoints(res, nil).WithOrgs(orgs), &entitlement.OverrideStore{Pool: pool, Orgs: orgs}, pool
}

func put(t *testing.T, st *entitlement.OverrideStore, ov entitlement.Override) {
	t.Helper()
	n, _ := entitlement.Lookup(ov.Name)
	if err := n.Check(ov); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(tenant.Background(), access.DefaultOrg, audit.Actor{Name: "test"}, ov); err != nil {
		t.Fatal(err)
	}
}

// T068 of spec 021: an override and the resolver at once – the stricter wins; limits join and all of
// them hold; the reason is the first that refuses, switches before limits.
func TestOverridesStricterWins(t *testing.T) {
	ctx := tenant.Background()
	res := entitlementtest.NewResolver()
	p, st, pool := withOverrides(t, res)
	member := entitlement.Subject{Org: access.DefaultOrg, Agent: "a"}
	admin := member
	admin.Admin = true

	put(t, st, entitlement.Override{Name: "agents.publish", Enabled: false})
	if d := denied(p.Allowed(ctx, entitlement.AgentsPublish, admin)); d == nil || d.Reason != "disabled" || d.Source != "admin" {
		t.Fatalf("turned off by the admin: %+v", d)
	}
	res.Disable("agents.publish")
	if d := denied(p.Allowed(ctx, entitlement.AgentsPublish, admin)); d == nil || d.Source != "resolver" {
		t.Fatalf("off by both, the resolver comes first: %+v", d)
	}
	res.Reset()

	put(t, st, entitlement.Override{Name: "agents.publish", Enabled: true, AdminOnly: true})
	if d := denied(p.Allowed(ctx, entitlement.AgentsPublish, member)); d == nil || d.Reason != "admin_only" || d.Source != "admin" {
		t.Fatalf("a member under admin_only: %+v", d)
	}
	if err := p.Allowed(ctx, entitlement.AgentsPublish, admin); err != nil {
		t.Fatalf("the platform under admin_only: %v", err)
	}

	// limits join: the admin's 2 is stricter than the resolver's 5
	res.Limit("runs.start", entitlement.Limit{N: 5, Period: entitlement.Day, Per: entitlement.PerOrg},
		entitlement.Limit{N: 50, Period: entitlement.Month, Per: entitlement.PerOrg})
	put(t, st, entitlement.Override{Name: "runs.start", Enabled: true,
		Limits: []entitlement.Limit{{N: 2, Period: entitlement.Day, Per: entitlement.PerAgent}}})
	do := func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = p.Do(ctx, tx, entitlement.RunsStart, member)
		if cerr := tx.Commit(ctx); cerr != nil {
			t.Fatal(cerr)
		}
		return err
	}
	for i := range 2 {
		if err := do(); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	if d := denied(do()); d == nil || d.Reason != "limit" || d.Source != "admin" || d.Limit != 2 || d.Used != 2 || d.Per != entitlement.PerAgent {
		t.Fatalf("the third run: %+v", d)
	}
	// a day and a month on one scope count one row: two runs are two, not four
	var used int64
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM entitlement_usage WHERE name = 'runs.start' AND per = 'org'`).Scan(&used); err != nil || used != 2 {
		t.Fatalf("counted per org: %d %v", used, err)
	}
	// the resolver's limit is stricter now: it refuses first, by the order org before agent
	res.Limit("runs.start", entitlement.Limit{N: 1, Period: entitlement.Day, Per: entitlement.PerOrg})
	if d := denied(do()); d == nil || d.Source != "resolver" || d.Per != entitlement.PerOrg {
		t.Fatalf("the resolver's limit: %+v", d)
	}

	// removed, the name is as the resolver alone answers
	if err := st.Delete(ctx, access.DefaultOrg, audit.Actor{Name: "test"}, "agents.publish"); err != nil {
		t.Fatal(err)
	}
	if err := p.Allowed(ctx, entitlement.AgentsPublish, member); err != nil {
		t.Fatalf("the override removed: %v", err)
	}
	var audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'entitlement.override'`).Scan(&audited); err != nil || audited != 4 {
		t.Fatalf("audit rows: %d %v", audited, err)
	}
}

// The open build with an override asks: Checks turns on with the first override and off with the last.
func TestOpenPointsCheckWithOverrides(t *testing.T) {
	ctx := tenant.Background()
	pool := testdb.New(t)
	orgs, err := entitlement.NewOrgs(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := entitlement.NewPoints(entitlement.OSS{}, nil).WithOrgs(orgs)
	st := &entitlement.OverrideStore{Pool: pool, Orgs: orgs}
	if p.Checks() {
		t.Fatal("the open build without overrides checks")
	}
	put(t, st, entitlement.Override{Name: "agents.create", Enabled: true, AdminOnly: true})
	if !p.Checks() {
		t.Fatal("the open build with an override does not check")
	}
	if err := st.Delete(ctx, access.DefaultOrg, audit.Actor{Name: "test"}, "agents.create"); err != nil {
		t.Fatal(err)
	}
	if p.Checks() {
		t.Fatal("the last override removed, the open build checks still")
	}
}

// An override the registry does not allow is refused before it is written.
func TestOverrideCheck(t *testing.T) {
	cases := map[string]entitlement.Override{
		"a limit on a switch":    {Name: "agents.publish", Limits: []entitlement.Limit{{N: 1, Per: entitlement.PerOrg}}},
		"a period on a gauge":    {Name: "agents.create", Limits: []entitlement.Limit{{N: 1, Period: entitlement.Day, Per: entitlement.PerOrg}}},
		"a meter without period": {Name: "runs.start", Limits: []entitlement.Limit{{N: 1, Per: entitlement.PerOrg}}},
		"a negative limit":       {Name: "runs.start", Limits: []entitlement.Limit{{N: -1, Period: entitlement.Day, Per: entitlement.PerOrg}}},
		"an unknown scope":       {Name: "runs.start", Limits: []entitlement.Limit{{N: 1, Period: entitlement.Day, Per: "team"}}},
	}
	for what, ov := range cases {
		n, _ := entitlement.Lookup(ov.Name)
		if err := n.Check(ov); err == nil {
			t.Errorf("%s passed", what)
		}
	}
	n, _ := entitlement.Lookup("runs.start")
	if err := n.Check(entitlement.Override{Name: "runs.start", Limits: []entitlement.Limit{{N: 0, Period: entitlement.Month, Per: entitlement.PerOrg}}}); err != nil {
		t.Errorf("a valid override: %v", err)
	}
}
