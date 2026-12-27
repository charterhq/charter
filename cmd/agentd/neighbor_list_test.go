package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/migrations"
)

// An agent with a list of changes beside a core of an earlier release: a list of one is worked on by both, and a run
// goes from one to the other between its steps. A list of two is more than the earlier core knows: a run it gets fails
// there, and nothing is changed twice.
func TestNeighborList(t *testing.T) {
	earlier := os.Getenv("CHARTER_NEIGHBOR_AGENTD")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool, ctx := testdb.New(t), tenant.Background()
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=50ms"})
	applyTracker(t, pool, tracker.URL)
	apply := func(version string, steps ...run.ActionStep) {
		t.Helper()
		scn := run.Scenario{Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "act", OutputSchema: json.RawMessage(`{"type":"object","required":["summary"]}`)}
		scn.SetActions(steps, nil)
		p, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": scn},
			Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive}}})
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, version, "abc"+version, p); err != nil {
			t.Fatal(err)
		}
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	model, _ := slowModel(t, 200*time.Millisecond)
	env := coreEnv(pool, model)
	now := startCore(t, buildCore(t), env...)
	old := startEarlier(t, earlier, env...)
	send := func(n int) {
		t.Helper()
		for i := range n {
			p := proxy{up: []*coreProcess{now, old}[i%2]}
			if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d,"at":%d}`, i, time.Now().UnixNano())); err != nil {
				t.Fatal(err)
			}
		}
		for deadline := time.Now().Add(60 * time.Second); count(`SELECT count(*) FROM runs WHERE state <> 'done'`) > 0; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				var why string
				_ = pool.QueryRow(ctx, `SELECT string_agg(v.version || ' ' || r.state || ' ' || j.state::text || ' ' || j.attempt || ' ' || coalesce(j.errors[array_length(j.errors, 1)] ->> 'error', ''), '; ')
					FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id LEFT JOIN river_job j ON j.args ->> 'run_id' = r.id::text AND j.state NOT IN ('completed') WHERE r.state <> 'done'`).Scan(&why)
				t.Fatalf("%d runs do not end: %s", count(`SELECT count(*) FROM runs WHERE state <> 'done'`), why)
			}
		}
	}
	defer func() {
		if !t.Failed() {
			return
		}
		var errs string
		_ = pool.QueryRow(ctx, `SELECT coalesce(string_agg(DISTINCT v.version || ' ' || (e ->> 'attempt') || ' ' || (e ->> 'error'), E'\n'), '') FROM river_job j, unnest(j.errors) e, runs r JOIN agent_versions v ON v.id = r.agent_version_id
			WHERE j.args ->> 'run_id' = r.id::text`).Scan(&errs)
		t.Logf("steps that were tried again:\n%s", errs)
	}()
	const n = 40
	first := run.ActionStep{ID: "create", Title: "Create", Function: "jira.create_issue"}
	apply("2.0.0", first)
	// since 0.40 the earlier core keeps its changes by steps too, and nothing tells them apart
	lists := count(fmt.Sprintf(`SELECT count(*) FROM core_replicas WHERE schema >= %d`, migrations.ChangeSteps)) == 2
	with, without, sent := 0, 0, 0
	for round := 0; round < 6 && (sent == 0 || !lists && (with == 0 || without == 0)); round++ { // until both had a hand in it, else nothing is shown
		send(n)
		sent += n
		with, without = count(`SELECT count(*) FROM drafts WHERE state = 'done'`), count(`SELECT count(*) FROM drafts WHERE coalesce(state, 'planned') = 'planned' AND result IS NOT NULL`)
	}
	if ok, made := count(`SELECT count(*) FROM runs WHERE status = 'ok'`), tracker.Count("create_issue"); ok != sent || made != sent {
		var why string
		_ = pool.QueryRow(ctx, `SELECT coalesce(string_agg(DISTINCT status || ' ' || error, '; '), '') FROM runs WHERE status <> 'ok'`).Scan(&why)
		t.Fatalf("a list of one: %d runs ok, %d changes, want %d: %s", ok, made, sent, why)
	}
	if !lists && (with == 0 || without == 0) {
		t.Errorf("changes of this core %d, of the earlier one %d", with, without)
	}

	apply("3.0.0", first, run.ActionStep{ID: "again", Title: "Create another", Function: "jira.create_issue"})
	before := tracker.Count("create_issue")
	send(n)
	made := tracker.Count("create_issue") - before
	marked := count(`SELECT count(*) FROM drafts d JOIN runs r ON r.id = d.run_id JOIN agent_versions v ON v.id = r.agent_version_id WHERE v.version = '3.0.0' AND d.called_at IS NOT NULL`)
	if made > marked || made > 2*n {
		t.Errorf("a list of two: %d changes by %d marks", made, marked)
	}
	if silent := count(`SELECT count(*) FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id WHERE v.version = '3.0.0' AND r.status = 'ok'
		AND (SELECT count(*) FROM drafts d WHERE d.run_id = r.id AND d.result IS NOT NULL) <> 2`); silent != 0 {
		t.Errorf("%d runs say ok and did not make both changes", silent)
	}
}
