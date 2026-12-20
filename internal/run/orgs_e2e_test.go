package run_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The engine on two organizations in the strict mode (spec 022, T033): a query without the organization
// of its work fails, so every job and every pass over every organization has to say where it works.
// alpha and beta each have alert-triage and hand it the same delivery; each run asks for an approval
// that expires, so the step, the wait and its deadline run in both; the passes over every organization
// (schedules, canaries, retention, cleanup, events) find nothing to fail on.
func TestTwoOrganizationsStrict(t *testing.T) {
	t.Setenv("CHARTER_TENANT_STRICT", "1")
	pool := newDB(t)
	sys := tenant.System(context.Background(), tenant.Installation)
	orgs := map[string]uuid.UUID{"alpha": uuid.New(), "beta": uuid.New()}
	for slug, id := range orgs {
		if _, err := pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)`, id, slug); err != nil {
			t.Fatal(err)
		}
	}
	scn := act
	scn.Approval = &run.Approval{Timeout: run.Duration(time.Second), OnTimeout: "cancel"}
	pkg, err := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{scn.Name: scn}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range orgs {
		if _, err := registry.Apply(tenant.With(context.Background(), id), pool, registry.Agent{Name: "alert-triage", Team: "sre"},
			"1.0.0", "abc123", pkg); err != nil {
			t.Fatal(err)
		}
	}
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`, `{"summary":"Disk full"}`}})

	runs := map[string]string{}
	for slug, org := range orgs {
		id, dup, err := eng.Accept(tenant.With(context.Background(), org), "alert-triage", "triage", envelope("d1", "fp1"))
		if err != nil || dup {
			t.Fatalf("%s: %s %v %v", slug, id, dup, err)
		}
		runs[slug] = id
	}
	for slug, org := range orgs {
		ctx := tenant.With(context.Background(), org)
		waitFor(t, slug+" run done", func() bool {
			var state string
			if err := pool.QueryRow(ctx, `SELECT state FROM runs WHERE id = $1`, runs[slug]).Scan(&state); err != nil {
				t.Fatal(err)
			}
			return state == string(run.Done)
		})
		var status string
		var waits, others int
		if err := pool.QueryRow(ctx, `SELECT status, (SELECT count(*) FROM waits WHERE run_id = r.id AND state = 'expired'),
			(SELECT count(*) FROM runs) FROM runs r WHERE r.id = $1`, runs[slug]).Scan(&status, &waits, &others); err != nil {
			t.Fatal(err)
		}
		if status != run.StatusCancelled || waits != 1 || others != 1 {
			t.Errorf("%s: status %s, expired waits %d, runs seen %d", slug, status, waits, others)
		}
	}
	if tools.CallCount() != 0 {
		t.Fatalf("an action ran without approval: %d", tools.CallCount())
	}
	// the passes over every organization
	ctx := tenant.Background()
	if _, err := eng.Tick(ctx); err != nil {
		t.Fatal("schedules:", err)
	}
	if _, err := eng.CanaryTick(ctx); err != nil {
		t.Fatal("canaries:", err)
	}
	if _, err := eng.CleanupObjects(ctx); err != nil {
		t.Fatal("cleanup:", err)
	}
	if _, _, err := eng.Retain(ctx); err != nil {
		t.Fatal("retention:", err)
	}
	if err := eng.DispatchNow(ctx); err != nil {
		t.Fatal("events:", err)
	}
	if n := strictRefusals(t, pool); n != 0 {
		t.Fatalf("%d jobs failed without an organization", n)
	}
}

// strictRefusals counts the errors of jobs of the queue that name a work without an organization.
func strictRefusals(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(tenant.Infra(context.Background()), `SELECT count(*) FROM river_job WHERE errors::text LIKE '%no organization in context%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
