package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// A service token hands runs to agents of the service account and to agents the platform listed for
// it; to any other agent it gets the canonical 404 before anything of the agent is read. It reads
// back only the runs it handed in. A delivery is keyed by its agent: the same id at another agent is
// a new run, and a repeat of a delivery someone else handed in tells nothing of its run.
func TestIntakeOfServiceTokens(t *testing.T) {
	e := setup(t, advise, `{"verdict":"a"}`, `{"verdict":"b"}`, `{"verdict":"c"}`, `{"verdict":"d"}`, `{"verdict":"e"}`)
	e.s.Tokens["other-token"] = "other"
	callable := advise
	callable.Triggers = []run.Trigger{{Type: "call", Source: "agents"}}
	pkg := run.Package{
		Scenarios:   map[string]run.Scenario{"triage": callable},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive}},
	}
	republish(t, e, pkg)
	alice := testdb.Account(t, e.pool, "https://idp.example.com", "alice-sub", "alice")
	b, _ := json.Marshal(pkg)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "a-demo", Team: "t", OwnerID: alice}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	const notFound = `{"code":"not_found","error":"not found"}` + "\n"
	send := func(token, method, path, delivery string, body any) (int, string, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			j, _ := json.Marshal(body)
			rd = bytes.NewReader(j)
		}
		req, _ := http.NewRequest(method, e.srv.URL+path, rd)
		req.Header.Set("Authorization", "Bearer "+token)
		if delivery != "" {
			req.Header.Set("X-Charter-Delivery-Id", delivery)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, string(raw), out
	}
	callOf := func(agent string) string { return "/v1/agents/" + agent + "/scenarios/triage/call?connection=sre" }
	input := map[string]any{"labels": map[string]any{}}

	// an agent of alice: not there for a service token, whatever the route
	msg := map[string]any{"conversation": "c1", "message_id": "m1", "author": "eve", "text": "hi"}
	for path, body := range map[string]any{callOf("a-demo"): input, "/v1/hooks/a-demo/sre/agents": input,
		"/v1/conversations/a-demo/sre/chat": msg, "/v1/launches/raw?agent=a-demo&scenario=triage&connection=sre": input} {
		if code, body, _ := send("kestra-token", "POST", path, "", body); code != http.StatusNotFound || body != notFound {
			t.Errorf("%s from a service token: %d %s", path, code, body)
		}
	}
	// the platform lists a-demo for kestra
	if code, _, out := send("cli-token", "PUT", "/v1/tokens/lead/agents/a-demo", "", nil); code != http.StatusUnprocessableEntity || out["code"] != "platform_token" {
		t.Fatalf("a platform token: %d %v", code, out)
	}
	if code, body, _ := send("cli-token", "PUT", "/v1/tokens/nobody/agents/a-demo", "", nil); code != http.StatusNotFound || body != notFound {
		t.Fatalf("a token that is not there: %d %s", code, body)
	}
	if code, body, _ := send("cli-token", "PUT", "/v1/tokens/kestra/agents/no-agent", "", nil); code != http.StatusNotFound || body != notFound {
		t.Fatalf("an agent that is not there: %d %s", code, body)
	}
	if code, _, _ := send("kestra-token", "PUT", "/v1/tokens/kestra/agents/a-demo", "", nil); code != http.StatusForbidden {
		t.Fatalf("a service token lists agents for itself: %d", code)
	}
	if code, _, out := send("cli-token", "PUT", "/v1/tokens/kestra/agents/a-demo", "", nil); code != http.StatusOK {
		t.Fatalf("list a-demo for kestra: %d %v", code, out)
	}
	if code, _, out := send("cli-token", "GET", "/v1/tokens/kestra/agents", "", nil); code != http.StatusOK || len(out["agents"].([]any)) != 1 {
		t.Fatalf("the agents of kestra: %d %v", code, out)
	}
	var audits int
	_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'token.agents' AND target = 'kestra'`).Scan(&audits)
	if audits != 1 {
		t.Fatalf("audit rows: %d", audits)
	}
	code, _, out := send("kestra-token", "POST", callOf("a-demo")+"&wait=30s", "d1", input)
	if code != http.StatusOK || out["status"] != run.StatusOK {
		t.Fatalf("a listed agent: %d %v", code, out)
	}
	mine := out["run_id"].(string)
	var acceptedToken string
	_ = e.pool.QueryRow(tenant.Background(), `SELECT coalesce(accepted_token, '') FROM runs WHERE id = $1`, mine).Scan(&acceptedToken)
	if acceptedToken != "kestra" {
		t.Fatalf("the run does not name the token that handed it in: %q", acceptedToken)
	}
	if code, _, _ := send("kestra-token", "GET", "/v1/runs/"+mine, "", nil); code != http.StatusOK {
		t.Fatalf("kestra reads the run it handed in: %d", code)
	}
	if code, _, _ := send("kestra-token", "GET", "/v1/runs", "", nil); code != http.StatusForbidden {
		t.Fatalf("a service token lists runs: %d", code)
	}

	// the same delivery id at another agent is another delivery: a new run, nothing of a-demo
	code, _, out = send("kestra-token", "POST", callOf("alert-triage"), "d1", input)
	if code != http.StatusAccepted || out["duplicate"] != false || out["run_id"] == mine {
		t.Fatalf("the same id at another agent: %d %v", code, out)
	}
	// a repeat: kestra and the platform see the run, another service token gets the canonical 404
	if code, _, out := send("kestra-token", "POST", callOf("a-demo")+"&wait=30s", "d1", input); code != http.StatusOK ||
		out["duplicate"] != true || out["run_id"] != mine {
		t.Fatalf("kestra repeats its delivery: %d %v", code, out)
	}
	if code, _, out := send("cli-token", "POST", callOf("a-demo"), "d1", input); code != http.StatusAccepted || out["run_id"] != mine {
		t.Fatalf("the platform repeats it: %d %v", code, out)
	}
	if code, body, _ := send("other-token", "POST", callOf("alert-triage"), "d1", input); code != http.StatusNotFound || body != notFound {
		t.Fatalf("another token repeats a delivery it did not hand in: %d %s", code, body)
	}
	if code, body, _ := send("other-token", "GET", "/v1/runs/"+mine, "", nil); code != http.StatusNotFound || body != notFound {
		t.Fatalf("another token reads the run of kestra: %d %s", code, body)
	}

	// taken off the list: not there again
	if code, _, _ := send("cli-token", "DELETE", "/v1/tokens/kestra/agents/a-demo", "", nil); code != http.StatusOK {
		t.Fatalf("take a-demo off: %d", code)
	}
	if code, body, _ := send("kestra-token", "POST", callOf("a-demo"), "d2", input); code != http.StatusNotFound || body != notFound {
		t.Fatalf("after the list: %d %s", code, body)
	}
}
