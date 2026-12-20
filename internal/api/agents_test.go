package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// An agent belongs to its owner: the owner sees it and its runs and switches it; someone else gets
// the same 404 as for nothing; the platform sees all and hands agents over.
func TestAgentOwner(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	ctx := tenant.Background()
	jane, john := login(t, e, p, "jane.doe", "/"), login(t, e, p, "john.roe", "/")
	accountOf := func(user string) uuid.UUID {
		var id uuid.UUID
		if err := e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = $1`, user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	janeID, johnID := accountOf("jane.doe"), accountOf("john.roe")
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	for name, owner := range map[string]uuid.UUID{"a-demo": janeID, "b-demo": johnID} {
		if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: name, Team: "t", OwnerID: owner}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
	}
	// a later publication does not change the owner
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "b-demo", Team: "t", OwnerID: janeID}, "1.0.1", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	var bRun string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, finished_at)
		SELECT gen_random_uuid(), v.id, 'b-demo', 's', 'c', '{}', 'done', 'ok', now(), now()
		FROM agent_versions v WHERE v.agent = 'b-demo' AND v.version = '1.0.0' RETURNING id`).Scan(&bRun); err != nil {
		t.Fatal(err)
	}
	raw := func(b *browser, method, path string, body any) (int, string) {
		t.Helper()
		code, out := b.do(t, method, path, body, true)
		j, _ := json.Marshal(out)
		return code, string(j)
	}
	names := func(out map[string]any) []string {
		var n []string
		for _, a := range out["agents"].([]any) {
			n = append(n, a.(map[string]any)["name"].(string))
		}
		return n
	}

	if _, out := jane.do(t, "GET", "/v1/agents", nil, false); len(names(out)) != 1 || names(out)[0] != "a-demo" {
		t.Fatalf("jane's agents: %v", names(out))
	}
	_, nothing := raw(jane, "GET", "/v1/agents/no-such", nil)
	for _, path := range []string{"/v1/agents/b-demo", "/v1/runs/" + bRun} {
		if code, body := raw(jane, "GET", path, nil); code != http.StatusNotFound || body != nothing {
			t.Fatalf("jane reads %s: %d %s", path, code, body)
		}
	}
	if code, out := jane.do(t, "GET", "/v1/runs?agent=b-demo", nil, false); code != http.StatusOK || len(out["runs"].([]any)) != 0 {
		t.Fatalf("jane filters by john's agent: %d %v", code, out)
	}
	if code, out := jane.do(t, "GET", "/v1/agents?owner="+johnID.String(), nil, false); code != http.StatusBadRequest || out["code"] != "bad_filter" {
		t.Fatalf("owner filter by a person: %d %v", code, out)
	}
	// rights before the state: a finished run of someone else is not found
	cancel := map[string]string{"reason": "stop"}
	if code, body := raw(jane, "POST", "/v1/runs/"+bRun+"/cancel", cancel); code != http.StatusNotFound || body != nothing {
		t.Fatalf("jane stops john's run: %d %s", code, body)
	}
	if code, out := john.do(t, "POST", "/v1/runs/"+bRun+"/cancel", cancel, true); code != http.StatusConflict || out["code"] != "run_finished" {
		t.Fatalf("john stops his finished run: %d %v", code, out)
	}
	if code, out := john.do(t, "GET", "/v1/agents/b-demo", nil, false); code != http.StatusOK ||
		out["owner"].(map[string]any)["name"] != "john.roe" || out["version"] != "1.0.1" {
		t.Fatalf("john's agent: %d %v", code, out)
	}

	// switches: the owner as off_owner, the platform as off_platform, which the owner cannot undo
	reason := map[string]string{"reason": "noisy"}
	if code, body := raw(jane, "POST", "/v1/agents/b-demo/stop", reason); code != http.StatusNotFound || body != nothing {
		t.Fatalf("jane switches john's agent off: %d %s", code, body)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/stop", reason, true); code != http.StatusOK {
		t.Fatalf("john switches off: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/stop", "platform-token", reason); code != http.StatusOK {
		t.Fatalf("the platform switches off: %d", code)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/resume", reason, true); code != http.StatusConflict || out["code"] != "off_platform" {
		t.Fatalf("john resumes what the platform switched off: %d %v", code, out)
	}
	// an off of the owner over the platform's would turn it into off_owner, which the owner then resumes
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/stop", reason, true); code != http.StatusConflict || out["code"] != "off_platform" {
		t.Fatalf("john switches off over the platform: %d %v", code, out)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/resume", reason, true); code != http.StatusConflict || out["code"] != "off_platform" {
		t.Fatalf("john resumes after switching off over the platform: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/resume", "platform-token", reason); code != http.StatusOK {
		t.Fatalf("the platform resumes: %d", code)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/stop", reason, true); code != http.StatusOK {
		t.Fatalf("john switches off again: %d %v", code, out)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/resume", reason, true); code != http.StatusOK {
		t.Fatalf("john resumes his own switch: %d %v", code, out)
	}

	// pauses: on → paused → off, back only through resume; what the platform holds the owner leaves
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/pause", reason, true); code != http.StatusOK || out["state"] != "paused" {
		t.Fatalf("john pauses: %d %v", code, out)
	}
	_, list := john.do(t, "GET", "/v1/agents", nil, false)
	for _, a := range list["agents"].([]any) {
		if a := a.(map[string]any); a["name"] == "b-demo" && a["state"] != "paused" {
			t.Fatalf("a paused agent: %v", a["state"])
		}
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/stop", reason, true); code != http.StatusOK || out["state"] != "stopped" {
		t.Fatalf("john stops a paused agent: %d %v", code, out)
	}
	if code, out := john.do(t, "POST", "/v1/agents/b-demo/pause", reason, true); code != http.StatusConflict || out["code"] != "stopped" {
		t.Fatalf("john pauses a stopped agent: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/resume", "platform-token", reason); code != http.StatusOK {
		t.Fatalf("the platform resumes: %d", code)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/pause", "platform-token", reason); code != http.StatusOK {
		t.Fatalf("the platform pauses: %d", code)
	}
	for _, path := range []string{"stop", "pause", "resume"} {
		if code, out := john.do(t, "POST", "/v1/agents/b-demo/"+path, reason, true); code != http.StatusConflict || out["code"] != "off_platform" {
			t.Fatalf("john %s over the platform's pause: %d %v", path, code, out)
		}
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/resume", "platform-token", reason); code != http.StatusOK {
		t.Fatalf("the platform resumes its pause: %d", code)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/b-demo/suspend", "platform-token", reason); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("the old suspend is gone: %d", code)
	}

	// a service token reads nothing
	if code, _ := call(t, e, "GET", "/v1/agents", "hook-token", nil); code != http.StatusForbidden {
		t.Fatalf("agents for a service token: %d", code)
	}
	code, out := call(t, e, "GET", "/v1/agents?owner="+johnID.String(), "platform-token", nil)
	if code != http.StatusOK || len(names(out)) != 1 || names(out)[0] != "b-demo" {
		t.Fatalf("the platform filters by owner: %d %v", code, out)
	}

	// the platform hands b-demo to jane: john loses it at once, jane gets its runs
	var gen int
	_ = e.pool.QueryRow(ctx, `SELECT generation FROM integrations_state`).Scan(&gen)
	if code, out := jane.do(t, "POST", "/v1/agents/b-demo/transfer", map[string]string{"account": janeID.String()}, true); code != http.StatusForbidden {
		t.Fatalf("a person transfers: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", "/v1/agents/b-demo/transfer", "platform-token", map[string]string{"account": janeID.String()}); code != http.StatusOK {
		t.Fatalf("transfer: %d %v", code, out)
	}
	if code, body := raw(john, "GET", "/v1/agents/b-demo", nil); code != http.StatusNotFound || body != nothing {
		t.Fatalf("john after the transfer: %d %s", code, body)
	}
	if code, _ := jane.do(t, "GET", "/v1/runs/"+bRun, nil, false); code != http.StatusOK {
		t.Fatalf("jane reads the run of her new agent: %d", code)
	}
	var gen2, audits int
	_ = e.pool.QueryRow(ctx, `SELECT generation FROM integrations_state`).Scan(&gen2)
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'agent.transfer' AND target = 'b-demo'`).Scan(&audits)
	if gen2 != gen+1 || audits != 1 {
		t.Fatalf("generation %d → %d, audit rows %d", gen, gen2, audits)
	}
	for _, c := range []struct{ agent, account string }{{"no-such", janeID.String()}, {"b-demo", uuid.NewString()}} {
		code, out := call(t, e, "POST", "/v1/agents/"+c.agent+"/transfer", "platform-token", map[string]string{"account": c.account})
		if code != http.StatusNotFound && code != http.StatusUnprocessableEntity {
			t.Fatalf("transfer %v: %d %v", c, code, out)
		}
	}
}
