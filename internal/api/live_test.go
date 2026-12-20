package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The platform grants and revokes a connection; every caller sees how each connection runs in the
// row of the agent; a launch names another place to answer only when the grant lets it.
func TestConnectionLive(t *testing.T) {
	e := setup(t, advise, `{"verdict":"a"}`, `{"verdict":"b"}`)
	callable := advise
	callable.Triggers = []run.Trigger{{Type: "call", Source: "agents"}}
	republish(t, e, run.Package{
		Scenarios:   map[string]run.Scenario{"triage": callable},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive}},
	})
	conn := func() map[string]any {
		t.Helper()
		code, out := call(t, e, "GET", "/v1/agents/alert-triage", "cli-token", nil)
		cs, _ := out["connections"].([]any)
		if code != http.StatusOK || len(cs) != 1 {
			t.Fatalf("agent: %d %v", code, out)
		}
		return cs[0].(map[string]any)
	}
	if c := conn(); c["declared"] != "active" || c["effective"] != "active" || len(c["pending"].([]any)) != 0 {
		t.Fatalf("a connection the platform applied: %v", c)
	}
	path := "/v1/agents/alert-triage/connections/sre/live"
	if code, _ := call(t, e, "PUT", path, "kestra-token", map[string]any{"version": "1.1.0"}); code != http.StatusForbidden {
		t.Fatalf("a service token grants: %d", code)
	}
	if code, out := call(t, e, "DELETE", path, "cli-token", nil); code != http.StatusOK {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, _ := call(t, e, "DELETE", path, "cli-token", nil); code != http.StatusNotFound {
		t.Fatalf("revoke again: %d", code)
	}
	if c := conn(); c["effective"] != run.EffUngranted {
		t.Fatalf("after the revoke: %v", c)
	}
	if code, out := call(t, e, "PUT", path, "cli-token", map[string]any{"version": "1.0.0"}); code != http.StatusConflict || out["code"] != "version_mismatch" {
		t.Fatalf("a grant on an old version: %d %v", code, out)
	}
	if code, out := call(t, e, "PUT", path, "cli-token", map[string]any{"version": "1.1.0"}); code != http.StatusOK || out["effective"] != "active" {
		t.Fatalf("grant: %d %v", code, out)
	}
	// the grant and the revoke are in the log, and so is the refusal of a token that is no administrator
	var granted, revoked, denied int
	_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FILTER (WHERE action = 'connection.live'),
		count(*) FILTER (WHERE action = 'connection.revoke'), count(*) FILTER (WHERE action = 'request.denied' AND actor_token = 'kestra')
		FROM audit_log`).Scan(&granted, &revoked, &denied)
	if granted < 1 || revoked != 1 || denied != 1 {
		t.Fatalf("the log: %d grants, %d revokes, %d refusals", granted, revoked, denied)
	}
	// reply_redirect is false: the place a launch names is not taken; with it, it is
	reply := func() *string {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/agents/alert-triage/scenarios/triage/call?connection=sre", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer cli-token")
		req.Header.Set("X-Charter-Reply-Channel", "elsewhere")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("call: %d %v", resp.StatusCode, out)
		}
		var ch *string
		_ = e.pool.QueryRow(tenant.Background(), `SELECT envelope -> 'reply' ->> 'channel' FROM runs WHERE id = $1`, out["run_id"]).Scan(&ch)
		return ch
	}
	if ch := reply(); ch != nil {
		t.Fatalf("a launch redirected the answer without reply_redirect: %s", *ch)
	}
	if code, out := call(t, e, "PUT", path, "cli-token", map[string]any{"version": "1.1.0", "reply_redirect": true}); code != http.StatusOK {
		t.Fatalf("grant with reply_redirect: %d %v", code, out)
	}
	if ch := reply(); ch == nil || *ch != "elsewhere" {
		t.Fatalf("a launch with reply_redirect: %v", ch)
	}
}
