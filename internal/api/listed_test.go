package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

const everyTool = "    isolated_keys: true\n    tools: all\n"

// uses publishes a version of the agent of alice with these tools and this action.
func (e systemEnv) uses(t *testing.T, version, action string, reads ...string) {
	t.Helper()
	p := run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act", Action: action, Tools: reads, Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}}},
		Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort"}, Status: run.ConnActive, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw",
			Event: &eventmap.Spec{Input: map[string]eventmap.Field{"issue_key": {Path: "$.issue.key"}}, ObjectKey: []eventmap.Part{{Path: "$.issue.key"}}}}}}}}
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, version, "sha"+version, b); err != nil {
		t.Fatal(err)
	}
}

func (e systemEnv) call(fn string, args string) (string, error) {
	out, err := e.guard.Call(tenant.Background(), driver.ToolScope{RunID: uuid.NewString(), Agent: "sorter", Owner: e.alice, Via: driver.ViaLoop, Declared: []string{"tracker." + fn}},
		"tracker."+fn, json.RawMessage(args))
	return string(out), err
}

func (e systemEnv) catalog(t *testing.T) run.CatalogSystem {
	t.Helper()
	all, err := e.s.Engine.Systems(tenant.Background())
	if err != nil {
		t.Fatal(err)
	}
	return run.CatalogSystems(all)[0]
}

func listedIn(c run.CatalogSystem) string {
	var out []string
	for _, f := range c.Functions {
		if f.Listed {
			out = append(out, f.Name+":"+f.Effect)
		}
	}
	return strings.Join(out, " ")
}

var described = []string{"list_projects", "get_issue", "whoami", "get_channel"}

// tools: all – what the server shows is seen by everybody after the first key; a read works when the owner agrees, a
// change always asks; what the server changes stops till the owner looks again.
func TestListedFunctions(t *testing.T) {
	e := newSystemEnv(t, everyTool)
	e.srv.SetFunctions(append([]string{"search"}, described...), []string{"assign_issue", "delete_issue", "post_message"})
	if got := listedIn(e.catalog(t)); got != "" {
		t.Fatalf("listed before any key: %s", got)
	}
	e.uses(t, "1.1.0", "tracker.delete_issue", "tracker.search", "tracker.get_issue")
	// asked for before anybody saw it
	if _, v, _ := e.do(t, "GET", at, "alice", nil); v.of("search") != "forbidden:" {
		t.Errorf("a function nobody has seen: %+v", v)
	}
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 || v.of("search") != "needs_consent:" || v.of("delete_issue") != "needs_consent:" || !strings.Contains(raw, `"listed":true`) {
		t.Fatalf("enter: %d %s", code, raw)
	}
	if got := listedIn(e.catalog(t)); got != "delete_issue:change search:read" {
		t.Fatalf("listed: %s", got)
	}
	if _, err := e.call("search", `{}`); err == nil || !strings.Contains(err.Error(), "has not agreed") {
		t.Fatalf("before the word of the owner: %v", err)
	}
	all := map[string]any{"search": map[string]any{}, "get_issue": map[string]any{}, "delete_issue": map[string]any{"mode": "auto"}}
	if code, x, _ := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": all}); code != 422 || x.Code != "auto_forbidden" {
		t.Fatalf("a change nobody described goes by itself: %d %+v", code, x)
	}
	all["delete_issue"] = map[string]any{"mode": "approval"}
	if code, x, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": all}); code != 200 || x.of("search") != "ok:" || x.of("delete_issue") != "ok:approval" {
		t.Fatalf("agree: %d %s", code, raw)
	}
	if out, err := e.call("search", `{}`); err != nil || !strings.Contains(out, "search") {
		t.Fatalf("read: %s %v", out, err)
	}
	if _, err := e.call("delete_issue", `{}`); err == nil || !strings.Contains(err.Error(), "changes the system") || e.srv.Count("delete_issue") != 0 {
		t.Fatalf("a change in the middle of thoughts: %v", err)
	}
	// a list that lacks it takes nothing from who agreed
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE system_tools SET tools = '[]'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE integrations_state SET generation = generation + 1`); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call("search", `{}`); err != nil {
		t.Fatalf("the list of somebody else stops the agent: %v", err)
	}
	// the server says now that it changes something: the same arguments, another function
	e.srv.SetFunctions(described, []string{"search", "assign_issue", "delete_issue", "post_message"})
	calls := e.srv.Count("search")
	if code, x, _ := e.do(t, "POST", at+"/check", "alice", nil); code != 200 || x.of("search") != "changed:" {
		t.Fatalf("checked: %d %+v", code, x)
	}
	if _, err := e.call("search", `{}`); err == nil || e.srv.Count("search") != calls {
		t.Fatalf("a read that became a change is called: %v", err)
	}
	// gone from the server
	e.srv.SetFunctions(described, []string{"assign_issue", "post_message"})
	if code, x, raw := e.do(t, "POST", at+"/check", "alice", nil); code != 200 || x.of("search") == "ok:" || !strings.Contains(raw, "not_listed") {
		t.Errorf("gone: %d %s", code, raw)
	}
}

// A connection made before the file opened the server agrees to a new function at the first try.
func TestListedOfOldConnection(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	if code, _, raw := e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatal(raw)
	}
	if _, err := integration.Apply(tenant.Background(), e.pool, []byte(strings.Replace(e.file, "    isolated_keys: true\n", everyTool, 1)), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	if code, _, raw := rawAt(t, e, "bob"); code != 200 {
		t.Fatal(raw)
	}
	e.uses(t, "1.1.0", "tracker.delete_issue", "tracker.get_issue")
	_, v, _ := e.do(t, "GET", at, "alice", nil)
	if code, x, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "delete_issue": map[string]any{}}}); code != 200 || x.of("delete_issue") != "ok:approval" {
		t.Fatalf("agree: %d %s", code, raw)
	}
}

// rawAt connects the agent of another person: the list of the server becomes known by their key.
func rawAt(t *testing.T, e systemEnv, who string) (int, systemView, string) {
	t.Helper()
	p := run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Tools: []string{"tracker.get_issue"}}}, Connections: map[string]run.Connection{}}
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "helper", Team: "t", OwnerID: e.bob}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}
	return e.do(t, "PUT", "helper/systems/tracker", who, key(borisKey))
}

// "*" is what the file describes: a new read of the server comes to nobody by itself.
func TestListedStar(t *testing.T) {
	e := newSystemEnv(t, everyTool)
	e.srv.SetFunctions(append([]string{"search"}, described...), []string{"assign_issue"})
	e.uses(t, "1.1.0", "tracker.assign_issue", "tracker.*")
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 || v.of("search") != "" || v.of("get_issue") == "" || len(v.Functions) != 5 {
		t.Fatalf("star: %d %s", code, raw)
	}
}

// The change nobody described: the owner says yes, one request goes; without an error it is done and the journal says
// that nobody checked, with one inside of the answer it is not known. Closed since – nothing goes.
func TestListedChange(t *testing.T) {
	for name, tc := range map[string]struct {
		answer, status, outcome string
		close                   bool
		sent                    int
	}{
		"done":           {`{"message":"deleted"}`, "ok", "done", false, 1},
		"empty":          {``, "ok", "done", false, 1},
		"error inside":   {`{"message":"deleted","issue":{"success":false}}`, "failed", "unknown", false, 1},
		"closed by then": {`{"message":"deleted"}`, "failed", "", true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := &between{}
			e := &changeEnv{newSystemEnvWith(t, everyTool, run.ConnActive, &stub.Model{Outputs: []string{`{"issue_key":"OPS-1"}`}}, func(b tools.Backend) tools.Backend { return hooked{b, h} }), h}
			e.srv.SetAnswer("delete_issue", tc.answer)
			e.uses(t, "1.1.0", "tracker.delete_issue", "tracker.get_issue")
			_, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
			if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "delete_issue": map[string]any{}}}); code != 200 {
				t.Fatal(raw)
			}
			id := e.event(t, "OPS-1", origin)
			w, fp := e.wait(t, id)
			if tc.close {
				if _, err := integration.Apply(tenant.Background(), e.pool, []byte(strings.Replace(e.file, "    tools: all\n", "", 1)), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
					t.Fatal(err)
				}
			}
			if code, raw := e.answer(t, "alice", w, fp, "approve"); code != http.StatusOK && code != http.StatusNoContent {
				t.Fatalf("answer: %d %s", code, raw)
			}
			status, text := e.done(t, id)
			if status != tc.status || e.srv.Count("delete_issue") != tc.sent {
				t.Fatalf("%s %q, sent %d", status, text, e.srv.Count("delete_issue"))
			}
			if got := e.one(t, `SELECT outcome FROM tool_changes WHERE run_id = $1`, id); got != tc.outcome {
				t.Errorf("outcome %q", got)
			}
			said := e.one(t, `SELECT string_agg(data::text, ' ') FROM journal_events WHERE run_id = $1 AND kind = 'tool.change_sent'`, id)
			if strings.Contains(said, `"unchecked": true`) != (tc.outcome == "done") {
				t.Errorf("journal: %s", said)
			}
		})
	}
}

// An argument the installation closed is not shown and does not go.
func TestClosedArgument(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	file := strings.Replace(e.file, `get_issue: {title: "Read an issue", effect: read}`, `get_issue: {title: "Read an issue", effect: read, closed_args: [file]}`, 1)
	if _, err := integration.Apply(tenant.Background(), e.pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	e.srv.SetSchema("get_issue", map[string]any{"type": "object", "properties": map[string]any{"issue_key": map[string]any{"type": "string"}, "file": map[string]any{"type": "string"}}})
	_, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": both}); code != 200 {
		t.Fatal(raw)
	}
	l, err := e.guard.List(tenant.Background(), driver.ToolScope{RunID: uuid.NewString(), Agent: "sorter", Owner: e.alice, Via: driver.ViaLoop, Declared: []string{"tracker.get_issue"}})
	if err != nil || len(l.Defs) != 1 || strings.Contains(string(l.Defs[0].InputSchema), "file") || !strings.Contains(string(l.Defs[0].InputSchema), "issue_key") {
		t.Fatalf("what the model sees: %+v %v", l, err)
	}
	if _, err := e.call("get_issue", `{"issue_key":"OPS-1","file":"/etc/passwd"}`); err == nil || !strings.Contains(err.Error(), "closed") || e.srv.Count("get_issue") != 0 {
		t.Fatalf("a closed argument went: %v", err)
	}
	if _, err := e.call("get_issue", `{"issue_key":"OPS-1"}`); err != nil {
		t.Fatal(err)
	}
}
