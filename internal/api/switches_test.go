package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

const (
	mine = "/v1/me/systems/tracker/functions"
	ours = "/v1/organization/systems/tracker/functions"
)

type functionList []accesses.FunctionItem

func (l functionList) of(name string) accesses.FunctionItem {
	for _, it := range l {
		if it.Name == name {
			return it
		}
	}
	return accesses.FunctionItem{Off: "not in the list"}
}

func (e systemEnv) functions(t *testing.T, method, path, who string, body any) (int, functionList, string) {
	t.Helper()
	code, raw := rawCall(t, e.env, method, path, who, body)
	var v struct{ Items functionList }
	_ = json.Unmarshal([]byte(raw), &v)
	return code, v.Items, raw
}

// flip switches a function for the agents of a person, shut closes it for the organization.
func (e systemEnv) flip(t *testing.T, who, fn string, on bool) {
	t.Helper()
	effect := "change"
	if strings.HasPrefix(fn, "get_") || fn == "search" {
		effect = "read"
	}
	if code, _, raw := e.functions(t, "PATCH", mine, who, map[string]any{"functions": map[string]any{fn: map[string]any{"on": on, "effect": effect}}}); code != 200 {
		t.Errorf("switch %s: %d %s", fn, code, raw)
	}
}

func (e systemEnv) shut(t *testing.T, fn string, closed bool) {
	t.Helper()
	if code, _, raw := e.functions(t, "PATCH", ours, "cli-token", map[string]any{"functions": map[string]any{fn: map[string]any{"closed": closed}}}); code != 200 {
		t.Errorf("close %s: %d %s", fn, code, raw)
	}
}

// Off is off at the next call of every agent of the person, and on gives back what each had and nothing more.
func TestSwitch(t *testing.T) {
	e := newKeysEnv(t) // sorter and second of alice may read
	calls := func() int { return e.srv.Count("get_issue") }
	_, l, raw := e.functions(t, "GET", mine, "alice", nil)
	if it := l.of("get_issue"); !it.On || len(it.Agents) != 2 || it.Agents[0].Owner != "" {
		t.Fatalf("the list: %s", raw)
	}
	e.flip(t, "alice", "get_issue", false)
	n := calls()
	for _, a := range []string{"sorter", "second"} {
		if _, err := e.read(a, e.alice); err == nil || !strings.Contains(err.Error(), "switched off") || calls() != n {
			t.Errorf("%s reads what is off: %v", a, err)
		}
	}
	if _, l, raw = e.functions(t, "GET", mine, "alice", nil); l.of("get_issue").Off != "owner" || len(l.of("get_issue").Agents) != 2 {
		t.Errorf("off: %s", raw)
	}
	// the agreement is as it was, and the card says what stands above it
	if _, v, raw := e.do(t, "GET", at, "alice", nil); v.of("get_issue") != "ok:" || !strings.Contains(raw, `"off":"owner"`) {
		t.Errorf("the card: %s", raw)
	}
	if got := e.one(t, `SELECT details::text FROM audit_log WHERE action = 'system.switched'`); !strings.Contains(got, `"off": ["get_issue"]`) || !strings.Contains(got, `"agents": 2`) {
		t.Errorf("audit: %s", got)
	}
	// another key and no key at all change nothing in it
	if code, raw := e.call(t, "PUT", "/v1/me/keys/"+e.key, "alice", another(borisKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	e.agree(t, "sorter")
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Errorf("agreed to anew, and still off: %v", err)
	}
	e.flip(t, "alice", "assign_issue", true)
	e.flip(t, "alice", "get_issue", true)
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "boris") {
		t.Errorf("on again: %s %v", out, err)
	}
	if _, v, _ := e.do(t, "GET", at, "alice", nil); v.of("assign_issue") != "needs_consent:" {
		t.Errorf("a switch agreed for the owner: %+v", v)
	}
	// of bob nothing is said to alice, and his switch is his
	e.flip(t, "bob", "get_issue", false)
	if _, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("the switch of another person: %v", err)
	}
}

// An administrator closes for everybody, and opening gives back what each person chose.
func TestSwitchOfOrganization(t *testing.T) {
	e := newKeysEnv(t)
	e.flip(t, "bob", "get_issue", false)
	_, l, raw := e.functions(t, "GET", ours, "cli-token", nil)
	if it := l.of("get_issue"); !it.On || len(it.Agents) != 2 || it.Agents[0].Owner != "alice" || strings.Contains(raw, `"title":"Mine"`) {
		t.Fatalf("the list of an administrator: %s", raw)
	}
	e.shut(t, "get_issue", true)
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "an administrator closed") {
		t.Errorf("closed: %v", err)
	}
	e.flip(t, "alice", "get_issue", true) // her word does not open it
	if _, l, raw = e.functions(t, "GET", mine, "alice", nil); l.of("get_issue").Off != "organization" {
		t.Errorf("the person is not told: %s", raw)
	}
	if _, err := e.read("sorter", e.alice); err == nil {
		t.Error("a person opened what an administrator closed")
	}
	e.shut(t, "get_issue", false)
	if _, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("opened: %v", err)
	}
	if _, l, raw = e.functions(t, "GET", mine, "bob", nil); l.of("get_issue").Off != "owner" {
		t.Errorf("the choice of bob is lost: %s", raw)
	}
	if got := e.one(t, `SELECT string_agg((details ->> 'closed') || (details ->> 'opened'), ' ' ORDER BY at) FROM audit_log WHERE action = 'system.closed'`); got != `["get_issue"][] []["get_issue"]` {
		t.Errorf("audit: %s", got)
	}
	// closed stays closed when the system leaves the file and comes back
	e.shut(t, "get_issue", true)
	if _, err := e.pool.Exec(tenant.Background(), `WITH s AS (DELETE FROM integration_systems RETURNING *) SELECT 1 FROM s`); err != nil {
		t.Fatal(err)
	}
	if n := e.one(t, `SELECT count(*)::text FROM system_closed`); n != "1" {
		t.Errorf("%s closed functions after the system left the file", n)
	}
}

func TestSwitchRefused(t *testing.T) {
	e := newKeysEnv(t)
	set := func(fn string, v map[string]any) map[string]any {
		return map[string]any{"functions": map[string]any{fn: v}}
	}
	off := map[string]any{"on": false, "effect": "read"}
	for _, c := range []struct {
		name, path, who string
		body            any
		code            int
		want            string
	}{
		{"a token for a person", mine, "cli-token", set("get_issue", off), 403, "person_only"},
		{"a member for the organization", ours, "alice", set("get_issue", map[string]any{"closed": true}), 403, ""},
		{"another system", "/v1/me/systems/nope/functions", "alice", set("get_issue", off), 404, "system_unknown"},
		{"no such function", mine, "alice", set("nope", off), 422, "function_unknown"},
		{"one of two is wrong", mine, "alice", map[string]any{"functions": map[string]any{"get_issue": off, "nope": off}}, 422, "function_unknown"},
		{"without what was seen", mine, "alice", set("get_issue", map[string]any{"on": false}), 422, "invalid"},
		{"on is not said", mine, "alice", set("get_issue", map[string]any{"effect": "read"}), 400, "invalid"},
		{"nothing", mine, "alice", map[string]any{}, 422, "invalid"},
		{"closed is not said", ours, "cli-token", set("get_issue", map[string]any{}), 400, "invalid"},
	} {
		if code, _, raw := e.functions(t, "PATCH", c.path, c.who, c.body); code != c.code || !strings.Contains(raw, c.want) {
			t.Errorf("%s: %d %s", c.name, code, raw)
		}
	}
	// while an earlier core is at work "off" would not be true; "on" takes nothing away
	if _, err := e.pool.Exec(tenant.System(tenant.Background(), tenant.Installation), `INSERT INTO core_replicas (id, host, version, schema, state) VALUES (gen_random_uuid(), 'old', 'v0', 82, 'running')`); err != nil {
		t.Fatal(err)
	}
	if code, _, raw := e.functions(t, "PATCH", mine, "alice", set("get_issue", off)); code != http.StatusConflict || !strings.Contains(raw, "core_updating") {
		t.Errorf("beside an earlier core: %d %s", code, raw)
	}
	e.flip(t, "alice", "get_issue", true)
	if _, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("a refused switch took something: %v", err)
	}
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE action IN ('system.switched', 'system.closed')`); n != "1" {
		t.Errorf("%s entries of audit, want 1", n)
	}
}

// The question about a change that is off closes, and a yes given before does not carry it out.
func TestSwitchClosesQuestions(t *testing.T) {
	for name, off := range map[string]func(t *testing.T, e *changeEnv){
		"owner":         func(t *testing.T, e *changeEnv) { e.flip(t, "alice", "assign_issue", false) },
		"administrator": func(t *testing.T, e *changeEnv) { e.shut(t, "assign_issue", true) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newChangeEnv(t, run.ConnActive, "OPS-1")
			e.connect(t, "approval")
			id := e.event(t, "OPS-1", origin)
			w, fp := e.wait(t, id)
			if _, l, raw := e.functions(t, "GET", mine, "alice", nil); l.of("assign_issue").Waits != 1 {
				t.Errorf("the question is not counted: %s", raw)
			}
			e.flip(t, "bob", "assign_issue", false)
			if s := e.one(t, `SELECT state FROM waits WHERE id = $1`, w); s != "open" {
				t.Fatalf("the switch of another person closed it: %s", s)
			}
			off(t, e)
			if code, raw := e.answer(t, "alice", w, fp, "approve"); code < 400 {
				t.Errorf("a closed question is answered: %d %s", code, raw)
			}
			if st, text := e.done(t, id); st == "ok" || e.sent() != 0 {
				t.Errorf("%s %s, %d requests", st, text, e.sent())
			}
			// the next event is refused before anybody is asked, and the journal says who
			if st, text := e.done(t, e.event(t, "OPS-1", origin)); st == "ok" || !strings.Contains(text, "switched off") && !strings.Contains(text, "administrator closed") {
				t.Errorf("%s %s", st, text)
			}
		})
	}
}

// What the server shows first is on. A change it shows later is off till the person switches it on; a read is on.
func TestSwitchNew(t *testing.T) {
	e := newSystemEnv(t, everyTool)
	e.srv.SetFunctions(append([]string{"search"}, described...), []string{"assign_issue", "delete_issue", "post_message"})
	if code, _, raw := e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatal(raw)
	}
	if _, l, raw := e.functions(t, "GET", mine, "alice", nil); !l.of("delete_issue").On || !l.of("search").On {
		t.Fatalf("shown first: %s", raw)
	}
	e.srv.SetFunctions(append([]string{"find"}, described...), []string{"search", "close_all", "assign_issue", "delete_issue", "post_message"})
	e.uses(t, "1.1.0", "tracker.close_all", "tracker.get_issue")
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 {
		t.Fatal(raw)
	}
	_, l, raw := e.functions(t, "GET", mine, "alice", nil)
	if l.of("close_all").Off != "new" || l.of("search").Off != "new" || !l.of("find").On || !l.of("delete_issue").On || !l.of("assign_issue").On {
		t.Errorf("shown later: %s", raw)
	}
	// an agreement alone does not switch it on
	if code, x, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "close_all": map[string]any{}}}); code != 200 || x.of("close_all") != "ok:approval" || !strings.Contains(raw, `"off":"new"`) {
		t.Fatalf("agree: %d %s", code, raw)
	}
	if _, err := e.call("close_all", `{}`); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Errorf("a new change: %v", err)
	}
	e.flip(t, "alice", "close_all", true)
	if _, err := e.call("close_all", `{}`); err == nil || !strings.Contains(err.Error(), "changes the system") {
		t.Errorf("switched on it is a change as any other: %v", err)
	}
	// gone from the server, it can still be switched off
	e.srv.SetFunctions(described, []string{"assign_issue", "post_message"})
	if code, _, raw := e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatal(raw)
	}
	if _, l, raw := e.functions(t, "GET", mine, "alice", nil); !l.of("close_all").Gone || len(l.of("close_all").Agents) != 1 {
		t.Errorf("agreed to and gone: %s", raw)
	}
	e.flip(t, "alice", "close_all", false)
}
