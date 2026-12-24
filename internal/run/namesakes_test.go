package run_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// twoOrgs are two organizations besides the default one, each with an agent of the same name.
func twoOrgs(t *testing.T, pool *pgxpool.Pool, name string) [2]uuid.UUID {
	t.Helper()
	pkg, err := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{act.Name: act}})
	if err != nil {
		t.Fatal(err)
	}
	orgs := [2]uuid.UUID{uuid.New(), uuid.New()}
	for i, slug := range []string{"alpha", "beta"} {
		if _, err := pool.Exec(tenant.System(context.Background(), tenant.Installation),
			`INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)`, orgs[i], slug); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Apply(tenant.With(context.Background(), orgs[i]), pool, registry.Agent{Name: name, Team: "sre"}, "1.0.0", "abc", pkg); err != nil {
			t.Fatal(err)
		}
	}
	return orgs
}

// Two organizations have an agent of one name: the canaries of each are taken by themselves, in their
// organization, and a namesake without an integration stops nobody.
func TestCanariesOfNamesakes(t *testing.T) {
	pool := newDB(t)
	orgs := twoOrgs(t, pool, "deal-digest")
	due := func(org uuid.UUID, integration, next string) {
		t.Helper()
		ctx := tenant.With(context.Background(), org)
		if _, err := pool.Exec(ctx, `INSERT INTO integration_accesses (agent, integration, owner_account, origin, auth, check_path, state, set_by)
			SELECT 'deal-digest', $1, owner_id, 'https://crm.example.com', '{}', '/me', 'ok', owner_id FROM agents WHERE name = 'deal-digest' AND org_id = charter_org()`, integration); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO integration_canaries (agent, integration, version, baseline, next_at)
			VALUES ('deal-digest', $1, '1.0.0', '{}', now() + $2::interval)`, integration, next); err != nil {
			t.Fatal(err)
		}
	}
	due(orgs[0], "crm", "-1 minute")
	due(orgs[1], "crm", "1 hour")
	due(orgs[1], "mail", "-1 minute")

	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	eng.SetTrials(&canaryTrials{})
	if n, err := eng.CanaryTick(tenant.Background()); err != nil || n != 2 {
		t.Fatalf("tick: %d %v", n, err)
	}
	var wrong, later int
	if err := pool.QueryRow(tenant.System(context.Background(), tenant.Work), `
		SELECT (SELECT count(*) FROM river_job WHERE kind = 'charter_canary' AND NOT
		          ((args->>'org' = $1::text AND args->>'integration' = 'crm') OR (args->>'org' = $2::text AND args->>'integration' = 'mail'))),
		       (SELECT count(*) FROM integration_canaries WHERE org_id = $2::uuid AND integration = 'crm' AND next_at > now() + interval '50 minutes')`,
		orgs[0].String(), orgs[1].String()).Scan(&wrong, &later); err != nil {
		t.Fatal(err)
	}
	if wrong != 0 || later != 1 {
		t.Fatalf("%d canaries queued in another organization, the one not due moved: %v", wrong, later != 1)
	}
}

// An agent the default organization shares runs in another one: the stop, the limits and the events are
// of the organization of the run, not of the agent.
func TestSharedAgentIsOfTheOrganizationOfTheRun(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	if err := registry.SetShared(tenant.Background(), pool, "alert-triage", true, audit.System("test")); err != nil {
		t.Fatal(err)
	}
	org := uuid.New()
	if _, err := pool.Exec(tenant.System(context.Background(), tenant.Installation),
		`INSERT INTO organizations (id, name, slug) VALUES ($1, 'alpha', 'alpha')`, org); err != nil {
		t.Fatal(err)
	}
	orgs, err := entitlement.NewOrgs(tenant.Background(), pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub := entitlementtest.NewSubscriber("test")
	pts := entitlement.NewPoints(entitlement.OSS{}, nil).WithOrgs(orgs).WithSubscribers([]entitlement.Subscriber{sub})
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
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
	st := &entitlement.OverrideStore{Pool: pool, Orgs: orgs}
	set := func(org uuid.UUID, s entitlement.State) {
		t.Helper()
		if err := st.SetState(tenant.With(context.Background(), org), org, audit.Actor{Name: "test"}, s, "audit"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := tenant.With(context.Background(), org)
	start := func(key string) string {
		t.Helper()
		id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(key, key))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	status := func(id string) string {
		t.Helper()
		var state, status string
		waitFor(t, "run done", func() bool {
			_ = pool.QueryRow(ctx, `SELECT state, coalesce(status, '') FROM runs WHERE id = $1`, id).Scan(&state, &status)
			return state == string(run.Done)
		})
		return status
	}

	// the organization of the agent is held: a run of another one goes on
	set(access.DefaultOrg, entitlement.ReadOnly)
	first := start("s1")
	approvalOf(t, ch)
	// the organization of the run stops: its wait closes
	if n, err := eng.StopOrg(ctx, org, "audit"); err != nil || n != 1 {
		t.Fatalf("stopped %d %v", n, err)
	}
	if s := status(first); s != run.StatusSuspended {
		t.Fatalf("the run that waited: %s", s)
	}
	set(org, entitlement.Stopped)
	if s := status(start("s2")); s != run.StatusSuspended {
		t.Fatalf("a run in a stopped organization: %s", s)
	}
	var foreign, all int
	if err := pool.QueryRow(tenant.System(context.Background(), tenant.Work),
		`SELECT count(*) FILTER (WHERE org_id <> $1), count(*) FROM action_events`, org).Scan(&foreign, &all); err != nil {
		t.Fatal(err)
	}
	if foreign != 0 || all == 0 {
		t.Fatalf("%d events, %d of another organization", all, foreign)
	}
}
