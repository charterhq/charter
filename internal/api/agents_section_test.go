package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/testdb"
)

// GET /v1/agents for the section "Agents" (spec 012): the state, the mode and the activity of each
// agent; the same number of queries for one agent and for fifty; without the journal the state is
// unknown and the rest is there.
func TestAgentsSection(t *testing.T) {
	e := setup(t, run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"})
	ctx := context.Background()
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
	one, n1 := list("?owner=" + other.String())
	time.Sleep(2100 * time.Millisecond)
	many, n50 := list("?owner=" + service.String())
	// fifty and alert-triage of the setup
	if len(one) != 1 || len(many) != 51 {
		t.Fatalf("agents: %d and %d", len(one), len(many))
	}
	if n1 != n50 {
		t.Errorf("queries: %d for one agent, %d for fifty-one:\n%q\n%q", n1, n50, c.SQL(marks[1])[:n1], c.SQL(marks[2]))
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
