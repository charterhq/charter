package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// GET /v1/agents for the section "Agents" (spec 012): the state, the mode and the activity of each
// agent; the same number of queries for one agent and for fifty; without the journal the state is
// unknown and the rest is there.
func TestAgentsSection(t *testing.T) {
	e := setup(t, run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"})
	ctx := tenant.Background()
	var c testdb.Counter
	counted := testdb.Counted(t, e.pool, &c)
	e.s.Pool = counted
	e.s.Journal = journal.New(counted, journal.Options{})
	other := testdb.Account(t, e.pool, "https://idp.example", "sub-alice", "alice")
	service := testdb.Service(t, e.pool)

	pkg := func(status string) []byte {
		b, _ := json.Marshal(run.Package{
			Scenarios: map[string]run.Scenario{"triage": {Name: "triage", Description: "triages an alert", Level: 1, ModelClass: "c", Autonomy: "advise"}},
			Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: status,
				Triggers: map[string]run.ConnectionTrigger{"alerts": {}}}}})
		return b
	}
	apply := func(name string, owner uuid.UUID, status string) {
		t.Helper()
		a := registry.Agent{Name: name, Team: "t", OwnerID: owner}
		if _, err := registry.Apply(ctx, e.pool, a, "1.0.0", "sha", pkg(status)); err != nil {
			t.Fatal(err)
		}
	}
	addRun := func(agent, state, status string, ago time.Duration) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, started_at,
			                  finished_at, state_changed_at, updated_at)
			SELECT gen_random_uuid(), v.id, $1, 'triage', 'sre', '{}', $2, $3, now() - $4::interval, now() - $4::interval,
			       CASE WHEN $2 = 'done' THEN now() - $4::interval END, now(), now()
			FROM agent_versions v WHERE v.agent = $1`, agent, state, status, ago.String()); err != nil {
			t.Fatal(err)
		}
	}
	apply("w-demo", other, run.ConnActive)
	addRun("w-demo", "model", "", time.Minute)
	for k := range 50 {
		name := fmt.Sprintf("m-%02d", k)
		apply(name, service, run.ConnShadow)
		if k == 0 {
			addRun(name, "done", "failed", time.Hour)
		}
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO switches (agent, state, reason, changed_by) VALUES ('m-01', 'off_owner', 'noisy', 'ops')`); err != nil {
		t.Fatal(err)
	}

	var marks []int64
	list := func(query string) ([]map[string]any, int64) {
		t.Helper()
		mark := c.N()
		marks = append(marks, mark)
		code, out := call(t, e, "GET", "/v1/agents"+query, "cli-token", nil)
		if code != 200 {
			t.Fatalf("GET /v1/agents%s: %d %v", query, code, out)
		}
		if _, ok := out["as_of"].(string); !ok {
			t.Errorf("no as_of: %v", out)
		}
		var rows []map[string]any
		for _, a := range out["agents"].([]any) {
			rows = append(rows, a.(map[string]any))
		}
		return rows, c.Since(mark)
	}
	// warm what is cached apart from agents (the token), and let the stuck runs of the journal (cached 2 s)
	// expire before each count; the packages stay cold: each list reads versions not read before
	list("?owner=" + uuid.NewString())
	time.Sleep(2100 * time.Millisecond)
	// cold: the packages may be in the cache already (the running engine reads them), so at most one
	// query of packages more than warm; warm: the same for one agent and for fifty-one
	_, cold1 := list("?owner=" + other.String())
	time.Sleep(2100 * time.Millisecond)
	_, cold50 := list("?owner=" + service.String())
	time.Sleep(2100 * time.Millisecond)
	one, n1 := list("?owner=" + other.String())
	time.Sleep(2100 * time.Millisecond)
	many, n50 := list("?owner=" + service.String())
	if cold1 > n1+1 || cold50 > n50+1 {
		t.Errorf("cold queries: %d and %d against warm %d and %d", cold1, cold50, n1, n50)
	}
	// fifty and alert-triage of the setup
	if len(one) != 1 || len(many) != 51 {
		t.Fatalf("agents: %d and %d", len(one), len(many))
	}
	if n1 != n50 {
		t.Errorf("queries: %d for one agent, %d for fifty-one:\n%q\n%q", n1, n50, c.SQL(marks[3])[:n1], c.SQL(marks[4]))
	}

	w := one[0]
	now, _ := w["now"].(map[string]any)
	if w["state"] != "working" || w["mode"] != "live" || now["scenario"] != "triage" || now["label"] != "triages an alert" || now["running"] != 1.0 {
		t.Errorf("a working agent: %v", w)
	}
	if open, _ := w["open"].(map[string]any); open["running"] != 1.0 || open["waiting"] != 0.0 {
		t.Errorf("open of a working agent: %v", w["open"])
	}
	byName := map[string]map[string]any{}
	for _, a := range many {
		byName[a["name"].(string)] = a
	}
	if a := byName["m-00"]; a["state"] != "broken" || a["mode"] != "shadow" || a["last_finished"].(map[string]any)["status"] != "failed" {
		t.Errorf("a broken agent: %v", a)
	}
	if day, _ := byName["m-00"]["day"].(map[string]any); day["runs"] != 1.0 || day["failed"] != 1.0 {
		t.Errorf("the day of a broken agent: %v", byName["m-00"]["day"])
	}
	if a := byName["m-01"]; a["state"] != "stopped" {
		t.Errorf("a stopped agent: %v", a)
	}
	if a := byName["m-02"]; a["state"] != "idle" || a["now"] != nil || a["last_run_at"] != nil || a["alias"] != "" || a["digest"] == nil {
		t.Errorf("an idle agent: %v", a)
	}

	// the journal busy: 200, the state unknown (stopped still known), no activity
	jp, err := pgxpool.New(ctx, e.pool.Config().ConnString()+"&pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	defer jp.Close()
	held, err := jp.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	e.s.Journal = journal.New(jp, journal.Options{AcquireTimeout: 50 * time.Millisecond})
	busy, _ := list("?owner=" + service.String())
	for _, a := range busy {
		want := "unknown"
		if a["name"] == "m-01" {
			want = "stopped"
		}
		if a["state"] != want || a["day"] != nil || a["open"] != nil || a["now"] != nil {
			t.Errorf("%s without the journal: state %v, day %v, open %v", a["name"], a["state"], a["day"], a["open"])
		}
	}
}

// GET /v1/agents/{name} gives the live counters of the nodes: objects by stage (archived not counted),
// by scenario what goes on and the run that goes on now in words of the journal (spec 012, T027,
// T027a); GET /v1/agents/{name}/topology the topology of the latest version.
func TestAgentNodes(t *testing.T) {
	e := setup(t, run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"})
	e.s.Journal = journal.New(e.pool, journal.Options{})
	ctx := tenant.Background()
	p, _ := json.Marshal(run.Package{
		Scenarios: map[string]run.Scenario{
			"triage": {Name: "triage", Description: "triages an alert", Level: 1, ModelClass: "c", Autonomy: "advise"},
			"digest": {Name: "digest", Level: 1, ModelClass: "c", Autonomy: "advise"},
		},
		Object: &run.ObjectSpec{Stages: []run.Stage{{ID: "new", Title: "New"}, {ID: "done", Title: "Done"}}}})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "n-demo", Team: "t"}, "1.0.0", "sha", p); err != nil {
		t.Fatal(err)
	}
	var runID string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at, started_at, cost, cost_unknown)
		SELECT gen_random_uuid(), v.id, 'n-demo', 'triage', 'c', '{}', 'model', now() - interval '90 s', now() - interval '80 s', 0.012, false
		FROM agent_versions v WHERE v.agent = 'n-demo' RETURNING id::text`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	for _, st := range []struct{ kind, name string }{{"model_call", ""}, {"tool_call", "jira.get_issue"}, {"model_call", ""}, {"delivery", "answer"}} {
		if _, err := e.pool.Exec(ctx, `INSERT INTO run_steps (run_id, state, attempt, outcome, kind, name, status, started_at)
			VALUES ($1, 'model', 1, '', $2, $3, 'ok', now())`, runID, st.kind, st.name); err != nil {
			t.Fatal(err)
		}
	}
	for i, stage := range []string{"new", "new", "done", "gone"} {
		archived := "NULL"
		if i == 1 {
			archived = "now()"
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by, stage, archived_at)
			SELECT gen_random_uuid(), 'n-demo', 'c', $1, id, 'test', $2, `+archived+` FROM agent_versions WHERE agent = 'n-demo'`,
			fmt.Sprintf("k%d", i), stage); err != nil {
			t.Fatal(err)
		}
	}
	code, out := call(t, e, "GET", "/v1/agents/n-demo", "cli-token", nil)
	if code != 200 {
		t.Fatalf("GET /v1/agents/n-demo: %d %v", code, out)
	}
	nodes := out["nodes"].(map[string]any)
	stages, _ := json.Marshal(nodes["stages"])
	if string(stages) != `[{"id":"done","objects":1},{"id":"gone","objects":1},{"id":"new","objects":1}]` {
		t.Errorf("stages: %s", stages)
	}
	scns := map[string]map[string]any{}
	for _, x := range nodes["scenarios"].([]any) {
		m := x.(map[string]any)
		scns[m["scenario"].(string)] = m
	}
	tri, dig := scns["triage"], scns["digest"]
	if tri == nil || dig == nil || tri["running"] != 1.0 || dig["live"] != nil || dig["last_run_at"] != nil {
		t.Fatalf("scenarios: %v", nodes["scenarios"])
	}
	live := tri["live"].(map[string]any)
	callOf, _ := live["call"].(map[string]any)
	if live["run_id"] != runID || live["doing"] != "jira.get_issue" || live["step"] != 2.0 || live["cost"] != 0.012 ||
		live["elapsed_s"].(float64) < 79 || callOf["system"] != "jira" || callOf["function"] != "get_issue" {
		t.Errorf("live: %v", live)
	}
	// the cost unknown: no field; no call yet: the step of the machine
	for _, q := range []string{`UPDATE runs SET cost_unknown = true WHERE id = $1`, `DELETE FROM run_steps WHERE run_id = $1 AND kind <> 'model_call'`} {
		if _, err := e.pool.Exec(ctx, q, runID); err != nil {
			t.Fatal(err)
		}
	}
	_, out = call(t, e, "GET", "/v1/agents/n-demo", "cli-token", nil)
	for _, x := range out["nodes"].(map[string]any)["scenarios"].([]any) {
		if m := x.(map[string]any); m["scenario"] == "triage" {
			l := m["live"].(map[string]any)
			if _, has := l["cost"]; has || l["doing"] != "model" || l["call"] != nil {
				t.Errorf("live without a call and a cost: %v", l)
			}
		}
	}

	// the life of the object: 200 on an agent with an object, 409 without one, 400 on a period it does not know
	if code, out := call(t, e, "GET", "/v1/agents/n-demo/flow?period=30d", "cli-token", nil); code != 200 || out["period"] != "30d" || len(out["stages"].([]any)) < 2 {
		t.Errorf("flow: %d %v", code, out)
	}
	if code, out := call(t, e, "GET", "/v1/agents/alert-triage/flow", "cli-token", nil); code != 409 || out["code"] != "not_enabled" {
		t.Errorf("flow of an agent without an object: %d %v", code, out)
	}
	if code, out := call(t, e, "GET", "/v1/agents/n-demo/flow?period=1y", "cli-token", nil); code != 400 || out["code"] != "invalid_period" {
		t.Errorf("flow of 1y: %d %v", code, out)
	}
	code, topo := call(t, e, "GET", "/v1/agents/n-demo/topology", "cli-token", nil)
	if code != 200 || topo["version"] != "1.0.0" || len(topo["scenarios"].([]any)) != 2 || topo["object"] == nil {
		t.Errorf("topology: %d %v", code, topo)
	}
}

// PATCH /v1/agents/{name}: the alias and the colour; 422 on a bad one, 409 on a taken alias without
// naming its agent, null clears, a field not given stays; the answer is the agent (spec 012, T039).
func TestPatchAgent(t *testing.T) {
	e := setup(t, run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"})
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "o-demo", Team: "t"}, "1.0.0", "sha", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	patch := func(name string, body any) (int, map[string]any) {
		return call(t, e, "PATCH", "/v1/agents/"+name, "cli-token", body)
	}
	if code, out := patch("alert-triage", map[string]any{"alias": "Triage", "color": "violet"}); code != 200 || out["alias"] != "Triage" || out["color"] != "violet" || out["name"] != "alert-triage" {
		t.Fatalf("set: %d %v", code, out)
	}
	if code, out := patch("o-demo", map[string]any{"alias": "triage"}); code != 409 || out["code"] != "alias_taken" || strings.Contains(fmt.Sprint(out), "alert-triage") {
		t.Fatalf("taken: %d %v", code, out)
	}
	for _, bad := range []map[string]any{{"alias": strings.Repeat("x", 41)}, {"alias": 7}} {
		if code, out := patch("o-demo", bad); code != 422 || out["code"] != "invalid_alias" {
			t.Fatalf("alias %v: %d %v", bad, code, out)
		}
	}
	if code, out := patch("o-demo", map[string]any{"color": "#ff0000"}); code != 422 || out["code"] != "invalid_color" {
		t.Fatalf("colour: %d %v", code, out)
	}
	if code, out := patch("alert-triage", map[string]any{"alias": nil}); code != 200 || out["alias"] != "" || out["color"] != "violet" {
		t.Fatalf("null clears the alias, the colour stays: %d %v", code, out)
	}
	if code, _ := patch("nobody", map[string]any{"alias": "x"}); code != 404 {
		t.Fatalf("an agent not there: %d", code)
	}
}
