package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// A change of a system added in the interface goes without a question once an administrator says that it is easily put back
// and what names its target, and the owner agrees. The word ends with the arguments it was about, and when it is taken back.
func TestByItselfOnAddedServer(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	for _, sql := range []string{`DELETE FROM integration_systems`, `INSERT INTO organization_members (org_id, account_id, role) SELECT id, '` + e.alice.String() + `', 'admin' FROM organizations ON CONFLICT (org_id, account_id) DO UPDATE SET role = 'admin'`} {
		if _, err := e.pool.Exec(tenant.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	e.reread(t)
	str := map[string]any{"type": "string"}
	issue := map[string]any{"type": "object", "properties": map[string]any{"issue_key": str, "note": str, "tags": map[string]any{"type": "array"}}, "required": []string{"issue_key"}}
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"assign_issue"}, Keys: map[string]string{"anna": annaKey},
		Schemas: map[string]map[string]any{"get_issue": {"type": "object"}, "assign_issue": issue}, Answers: map[string]string{"assign_issue": `{"key":"OPS-1"}`}})
	_, v, _ := e.ask(t, "POST", "/check", "alice", form(srv.URL, nil))
	if code, _, raw := e.ask(t, "POST", "", "alice", form(srv.URL, map[string]any{"name": "tracker", "digest": v.Digest})); code != 201 {
		t.Fatalf("add: %d %s", code, raw)
	}
	agree := func(mode string) (int, string) {
		t.Helper()
		_, x, _ := e.do(t, "GET", at, "alice", nil)
		code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": x.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": mode}}})
		return code, raw
	}
	if code, _, raw := e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatalf("connect: %d %s", code, raw)
	}
	if code, raw := agree("auto"); code != 422 || !strings.Contains(raw, "auto_forbidden") {
		t.Fatalf("by itself before the word of an administrator: %d %s", code, raw)
	}
	let := func(who, arg string) (int, string) {
		t.Helper()
		code, _, raw := e.ask(t, "PATCH", "/tracker", who, map[string]any{"by_itself": map[string]string{"assign_issue": arg}})
		return code, raw
	}
	for _, arg := range []string{"note", "tags", "nothing"} { // not always given, not one thing, not there
		if code, raw := let("alice", arg); code != 422 && code != 400 {
			t.Errorf("target %s: %d %s", arg, code, raw)
		}
	}
	if code, _ := let("bob", "issue_key"); code < 400 {
		t.Errorf("a member gives the word: %d", code)
	}
	if code, raw := let("alice", "issue_key"); code != 200 {
		t.Fatalf("the word: %d %s", code, raw)
	}
	_, raw := rawCall(t, e.env, "GET", "/v1/organization/systems/tracker/functions", "alice", nil)
	if !strings.Contains(raw, `"by_itself":{"target":"issue_key","args":["issue_key"]}`) {
		t.Errorf("the functions: %s", raw)
	}
	if code, raw := agree("auto"); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
	id := e.event(t, "OPS-1", origin)
	if st, text := e.done(t, id); st != "ok" || srv.Count("assign_issue") != 1 || e.outcome(t, id) != "done:auto:OPS-1:" {
		t.Fatalf("%s %s, %d requests, %s", st, text, srv.Count("assign_issue"), e.outcome(t, id))
	}
	asks := func(what string) {
		t.Helper()
		e.wait(t, e.event(t, "OPS-1", origin))
		if n := srv.Count("assign_issue"); n != 1 {
			t.Errorf("%s: %d requests", what, n)
		}
	}
	// the server showed other arguments since
	b, _ := json.Marshal(map[string]any{"assign_issue": map[string]string{"target": "issue_key", "digest": "sha256:old"}})
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET by_itself = $1`, b); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	if _, raw := rawCall(t, e.env, "GET", "/v1/organization/systems/tracker/functions", "alice", nil); !strings.Contains(raw, `"stale":true`) {
		t.Errorf("a word about other arguments: %s", raw)
	}
	asks("other arguments")
	if code, raw := let("alice", ""); code != 200 {
		t.Fatalf("take back: %d %s", code, raw)
	}
	asks("taken back")
}
