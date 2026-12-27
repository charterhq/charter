package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// linkSchema is a brief with the files of the agent it makes.
const linkSchema = `{"type":"object","properties":{"work":{"type":"string"},"trigger":{"type":"string"},"package":{"type":"array","x-charter-collection":true,"x-charter-files":"changes",
	"items":{"type":"object","properties":{"id":{"type":"string"},"path":{"type":"string"},"content":{"type":"string"},"deleted":{"type":"boolean"}}}}}}`

const pageMark = "PAGEMARK the duty changes on Monday"

// linkEnv is an installation with a wiki, whose links the agent builder reads, and the agent nosy that is not let to.
type linkEnv struct {
	env
	wiki       *testmcp.Server
	model      *stub.Model
	alice, bob uuid.UUID
	object     map[string]string // of an agent
	conv       map[string]string
	// tree answers get_tree instead of the server, when set.
	tree func(args map[string]any) (json.RawMessage, error)
}

// treeBackend is a server whose folders are of the test.
type treeBackend struct {
	tools.Backend
	e *linkEnv
}

func (b treeBackend) Call(ctx context.Context, agent, fn string, args json.RawMessage) (json.RawMessage, error) {
	if fn != "get_tree" || b.e.tree == nil {
		return b.Backend.Call(ctx, agent, fn, args)
	}
	var in map[string]any
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	return b.e.tree(in)
}

func newLinkEnv(t *testing.T, page string) *linkEnv {
	t.Helper()
	pool, ctx := testdb.New(t), tenant.Background()
	e := &linkEnv{model: &stub.Model{}, object: map[string]string{}, conv: map[string]string{},
		alice: testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice"), bob: testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")}
	p := run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object", MaxToolCalls: 5,
			Tools: []string{run.BuiltinLinks}, OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: "message", Source: "requests"}}}},
		Object: &run.ObjectSpec{Schema: linkSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb}}}},
	}
	b, _ := json.Marshal(p)
	for _, name := range []string{"builder", "nosy"} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: name, Team: "t", OwnerID: e.bob}, "1.0.0", "sha", b); err != nil {
			t.Fatal(err)
		}
		testdb.OpenAgent(t, pool, name)
	}
	e.wiki = testmcp.Start(t, testmcp.Config{Read: []string{"whoami", "get_page", "get_tree"}, Header: "X-Key", Keys: map[string]string{"anna": annaKey, "boris": borisKey},
		Answers: map[string]string{"whoami": `{"login":"{key}"}`, "get_page": page}})
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
systems:
  - name: wiki
    title: Wiki
    mcp: {url: "` + e.wiki.URL + `", max_result_bytes: 1048576}
    addresses: ["https://wiki.example.com"]
    isolated_keys: true
    auth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: "{key}"}]}
    check: {function: whoami, expect: "$.login"}
    acts_as: {function: whoami, path: "$.login"}
    functions:
      whoami: {title: "Whose key it is", effect: read}
      get_page: {title: "Read a page", effect: read}
      get_tree: {title: "List files", effect: read}
    links:
      - url: "/{repo+}"
        root: true
        except: ["-"]
        list: {function: get_tree, args: {repo: "{repo}"}, title: "{repo}", items: "$.items[?@.type=='blob'].path", entries: "$.items[*]", page: 3, next: {arg: after, from: "$.items[-1].id"}, item: "/{repo}/-/file/{item}"}
      - url: "/{repo+}/-/dir/{dir*}"
        list: {function: get_tree, args: {repo: "{repo}", dir: "{dir}"}, title: "{repo}/{dir}", items: "$.items[?@.type=='blob'].path", entries: "$.items[*]", page: 3, next: {arg: after, from: "$.items[-1].id"}, item: "/{repo}/-/file/{item}"}
      - url: "/{repo+}/-/file/{path+}"
        read: {function: get_page, args: {id: "{path}"}, text: "$.text", title: "$.title"}
      - url: "/pages/{id}"
        read: {function: get_page, args: {id: "{id}"}, text: "$.text", title: "$.title", version: "$.version"}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	values, err := secret.NewValues(pool, bytes.Repeat([]byte{7}, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	masker := secret.NewSet(nil)
	store, _ := secret.NewStore(secret.StoreConfig{Values: values, Masker: masker})
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	systems := &accesses.Systems{Pool: pool, Values: values, Store: store, Live: live.Snapshot, Sync: live.Sync,
		Mask: func(ctx context.Context, s string) string { return masker.In(ctx).String(s) },
		Dial: func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
			b, err := mcp.NewBackend(mcp.BackendConfig{URL: y.URL, Headers: h, Origin: y.Origin})
			return treeBackend{b, e}, err
		}}
	drv, _, _, _ := stub.Set(e.model)
	eng, err := run.New(pool, drv, run.Config{ScheduleInterval: -1, FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond, OrgStopInterval: -1, Masker: masker})
	if err != nil {
		t.Fatal(err)
	}
	eng.SetSystems(systems)
	eng.SetLinks(systems, func(agent string) bool { return live.Snapshot().ReadsLinks(agent, "builder") })
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	s := &api.Server{Pool: pool, Engine: eng, Tokens: map[string]string{"cli-token": "lead"}, Platform: map[string]bool{"lead": true}, Values: values, Log: slog.Default(),
		Live: live, Systems: systems, OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
		s.StopStreams()
		srv.Close()
	})
	e.env = env{srv: srv, pool: pool, s: s, people: map[string]string{"alice": testdb.Session(t, pool, e.alice), "bob": testdb.Session(t, pool, e.bob)}}
	for _, agent := range []string{"builder", "nosy"} {
		code, obj := call(t, e.env, "POST", "/v1/agents/"+agent+"/objects", "alice", map[string]any{"connection": "platform"})
		if code != 201 {
			t.Fatalf("object: %d %v", code, obj)
		}
		id := obj["id"].(string)
		if code, raw := rawCall(t, e.env, "PUT", "/v1/objects/"+id+"/members", "alice", []map[string]string{{"person": "alice", "role": "owner"}, {"person": "bob", "role": "member"}}); code != 200 {
			t.Fatalf("members: %d %s", code, raw)
		}
		code, conv := call(t, e.env, "POST", "/v1/objects/"+id+"/conversations", "alice", map[string]any{})
		if code != 201 {
			t.Fatalf("conversation: %d %v", code, conv)
		}
		e.object[agent], e.conv[agent] = id, conv["conversation"].(map[string]any)["id"].(string)
	}
	return e
}

type linkAnswer struct {
	Items []struct {
		URL, State, Reason, Title, Version, File, Text, System string
		Next, Size, Hidden                                     int
	}
}

// say sends a message as who; the model calls the tool with args and gets what is returned.
func (e *linkEnv) say(t *testing.T, agent, who, text, args string) (linkAnswer, string) {
	t.Helper()
	e.model.ToolCalls = append(e.model.ToolCalls, []stub.ToolCall{{Tool: run.LinksTool, Args: args}})
	e.model.Outputs = append(e.model.Outputs, `{"reply":"ok"}`)
	n := e.model.CallCount()
	code, out := call(t, e.env, "POST", "/v1/objects/"+e.object[agent]+"/conversations/"+e.conv[agent]+"/messages", who, map[string]any{"message_id": uuid.NewString(), "text": text})
	if code != 202 && code != 200 && code != 201 {
		t.Fatalf("message: %d %v", code, out)
	}
	if s := waitStatus(t, e.env, out["run_id"].(string)); s != run.StatusOK {
		t.Fatalf("run: %s", s)
	}
	if len(e.model.ToolResults) <= n {
		return linkAnswer{}, "" // the step had no tools
	}
	raw := e.model.ToolResults[n][0]
	var a linkAnswer
	_ = json.Unmarshal([]byte(raw), &a)
	return a, raw
}

// give is a new key of the person for the wiki.
func (e *linkEnv) give(t *testing.T, who, name, k string) (int, string) {
	t.Helper()
	return rawCall(t, e.env, "POST", "/v1/me/keys", who, map[string]any{"system": "wiki", "name": name, "address": "https://wiki.example.com", "fields": map[string]string{"key": k}})
}

// reads is what reads the links of the person to the wiki.
func (e *linkEnv) reads(t *testing.T, who string) accesses.LinkReads {
	t.Helper()
	var it accesses.LinkItem
	code, raw := rawCall(t, e.env, "GET", "/v1/me/systems/wiki", who, nil)
	if err := json.Unmarshal([]byte(raw), &it); code != 200 || err != nil || len(it.Reads) != 1 {
		t.Fatalf("what reads links: %d %s", code, raw)
	}
	return it.Reads[0]
}

const page1 = "https://wiki.example.com/pages/1"

func ask(urls ...string) string {
	b, _ := json.Marshal(map[string]any{"urls": urls})
	return string(b)
}

// An address is read with the key of who gave it and by nobody else's; the copy stays with the conversation, and a
// key taken back reads no more.
func TestReadLink(t *testing.T) {
	e := newLinkEnv(t, `{"text":"`+pageMark+` (as {key})","title":"Duty / rules","version":7}`)
	state := func(a linkAnswer, raw string) string {
		t.Helper()
		if len(a.Items) != 1 {
			t.Fatalf("answer: %s", raw)
		}
		return a.Items[0].State
	}
	if s := state(e.say(t, "builder", "alice", "our rules: "+page1+".", ask(page1))); s != run.LinkNoKey {
		t.Fatalf("no key: %s", s)
	}
	put := func(who, k string) (int, string) { return e.give(t, who, "", k) }
	if code, raw := put("alice", "wrong-key-MARK-0123456789"); code < 400 || strings.Contains(raw, "MARK") {
		t.Fatalf("a wrong key: %d %s", code, raw)
	}
	if code, raw := put("alice", annaKey); code != 200 || !strings.Contains(raw, `"state":"ok"`) || !strings.Contains(raw, `"acts_as":"anna"`) || strings.Contains(raw, "MARK") || strings.Contains(raw, e.wiki.URL) {
		t.Fatalf("alice: %d %s", code, raw)
	}
	if code, raw := put("alice", "wrong-key-MARK-0123456789"); code < 400 {
		t.Fatalf("a wrong key over a good one: %d %s", code, raw)
	}

	// the person says that the key is given, and the address of the message before is read
	a, raw := e.say(t, "builder", "alice", "done", ask(page1+"#part"))
	if state(a, raw) != run.LinkRead || a.Items[0].Text != pageMark+" (as anna)" || a.Items[0].Version != "7" || a.Items[0].File == "" || a.Items[0].System != "wiki" {
		t.Fatalf("read: %s", raw)
	}
	file := a.Items[0].File
	if code, raw := rawCall(t, e.env, "GET", "/v1/objects/"+e.object["builder"]+"/files/"+file, "bob", nil); code != 200 || !strings.Contains(raw, "PAGEMARK") {
		t.Errorf("the copy for a member: %d %s", code, raw)
	}

	// bob: the copy is of the conversation; anew it is read by his key and only when he gave the address
	calls := e.wiki.Count("get_page")
	if a, raw := e.say(t, "builder", "bob", "and what is there?", ask(page1)); state(a, raw) != run.LinkRead || a.Items[0].File != file || e.wiki.Count("get_page") != calls {
		t.Errorf("the copy: %s", raw)
	}
	in := string(e.model.InputAt(e.model.CallCount() - 1))
	if !strings.Contains(in, `"links": [{`) || !strings.Contains(in, page1) || strings.Contains(in, "PAGEMARK") {
		t.Errorf("the input names what was read, without its text: %s", in)
	}
	fresh := `{"urls":["` + page1 + `"],"fresh":true}`
	if s := state(e.say(t, "builder", "bob", "read it anew", fresh)); s != run.LinkNotGiven {
		t.Errorf("an address of alice for bob: %s", s)
	}
	if s := state(e.say(t, "builder", "bob", "read "+page1, fresh)); s != run.LinkNoKey {
		t.Errorf("bob without a key: %s", s)
	}
	if code, raw := put("bob", borisKey); code != 200 {
		t.Fatalf("bob: %d %s", code, raw)
	}
	if a, raw := e.say(t, "builder", "bob", "now", fresh); state(a, raw) != run.LinkRead || !strings.HasSuffix(a.Items[0].Text, "(as boris)") || a.Items[0].File == file {
		t.Errorf("bob by his key: %s", raw)
	}
	// nobody gave this one: a model that was told to by a text gets nothing
	if s := state(e.say(t, "builder", "alice", "go on", ask("https://wiki.example.com/pages/2"))); s != run.LinkNotGiven {
		t.Errorf("an address nobody gave: %s", s)
	}
	if s := state(e.say(t, "builder", "alice", "see https://evil.example/pages/1", ask("https://evil.example/pages/1"))); s != run.LinkUnsupported {
		t.Errorf("an address of no system: %s", s)
	}
	// a token acts for its owner and has no keys to read with
	if code, raw := rawCall(t, e.env, "GET", "/v1/me/systems", "cli-token", nil); code != 403 || !strings.Contains(raw, "person_only") {
		t.Errorf("a token: %d %s", code, raw)
	}
	// an agent the installation does not name is not offered the function, and the call goes nowhere
	calls = e.wiki.Count("get_page")
	if a, raw := e.say(t, "nosy", "alice", "read "+page1, ask(page1)); len(a.Items) != 0 || e.wiki.Count("get_page") != calls {
		t.Errorf("another agent reads: %s", raw)
	}

	// what a person switches off is off for agents, a link they send is theirs; an administrator closes both
	for _, c := range []struct {
		path, who string
		body      any
		want      string
	}{
		{"/v1/me/systems/wiki/functions", "alice", map[string]any{"get_page": map[string]any{"on": false, "effect": "read"}}, run.LinkRead},
		{"/v1/organization/systems/wiki/functions", "cli-token", map[string]any{"get_page": map[string]any{"closed": true}}, run.LinkNotOpened},
		{"/v1/organization/systems/wiki/functions", "cli-token", map[string]any{"get_page": map[string]any{"closed": false}}, run.LinkRead},
	} {
		if code, raw := rawCall(t, e.env, "PATCH", c.path, c.who, map[string]any{"functions": c.body}); code != 200 || !strings.Contains(raw, `"links":true`) {
			t.Fatalf("%s: %d %s", c.path, code, raw)
		}
		if a, raw := e.say(t, "builder", "alice", "again "+page1, fresh); state(a, raw) != c.want {
			t.Errorf("%s %v: %s", c.path, c.body, raw)
		}
	}

	// taken back: the copy stays, anew nothing is read
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/me/keys/"+e.reads(t, "alice").Key.ID, "alice", nil); code != 204 {
		t.Fatalf("revoke: %d %s", code, raw)
	}
	if s := state(e.say(t, "builder", "alice", "again "+page1, fresh)); s != run.LinkNoKey {
		t.Errorf("after the key is taken back: %s", s)
	}
	if s := state(e.say(t, "builder", "alice", "again", ask(page1))); s != run.LinkRead {
		t.Errorf("the copy after it: %s", s)
	}
	// the key has no right to the page: nothing is read, and the key stays good
	e.wiki.SetMode("403")
	if s := state(e.say(t, "builder", "bob", "anew", fresh)); s != run.LinkNotOpened {
		t.Errorf("a page the key has no right to: %s", s)
	}
	if r := e.reads(t, "bob"); r.State != "ok" {
		t.Errorf("the key after it: %+v", r)
	}
	// refused by the system: marked, and the next read does not ask it
	e.wiki.SetMode("401")
	if s := state(e.say(t, "builder", "bob", "anew", fresh)); s != run.LinkRefused {
		t.Errorf("a key that works no more: %s", s)
	}
	if r := e.reads(t, "bob"); r.State != "refused" || r.Key == nil {
		t.Errorf("the state of it: %+v", r)
	}
	e.wiki.SetMode("ok")

	var reads, onBehalf int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*), count(*) FILTER (WHERE on_behalf_account IS NOT NULL) FROM audit_log WHERE action = $1 AND details::text NOT LIKE '%wiki.example%'`, audit.LinkRead).
		Scan(&reads, &onBehalf); err != nil || reads != 4 || onBehalf != 4 {
		t.Errorf("the audit of reading: %d %d %v", reads, onBehalf, err)
	}

	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys/"+e.reads(t, "bob").Key.ID+"/check", "bob", nil); code != 200 || !strings.Contains(raw, `"state":"ok"`) {
		t.Errorf("checked again: %d %s", code, raw)
	}
	var kinds []string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT array_agg(DISTINCT action ORDER BY action) FROM audit_log WHERE action IN ('key.set', 'key.checked', 'key.deleted', 'link.read')
		AND target NOT LIKE '%http%'`).Scan(&kinds); err != nil || len(kinds) != 4 {
		t.Errorf("the audit: %v %v", kinds, err)
	}

	// a member who leaves takes the key away: the row and its value
	if err := (&account.Store{Pool: e.pool}).RemoveMember(tenant.Background(), tenant.DefaultOrg, e.bob, audit.System("test")); err != nil {
		t.Fatal(err)
	}
	var rows, vals int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT (SELECT count(*) FROM system_keys), (SELECT count(*) FROM secret_values)`).Scan(&rows, &vals); err != nil || rows != 0 || vals != 0 {
		t.Errorf("left after a member: %d keys, %d values, %v", rows, vals, err)
	}
}

// Neither the key nor the text of a page is in what the core keeps of a run: the text is the file of the
// conversation and nothing else.
func TestReadLinkLeaves(t *testing.T) {
	e := newLinkEnv(t, `{"text":"`+pageMark+`. Token `+"glpat"+`-Zx9Yw8Vu7Ts6Rq5Po4Nm and `+annaKey+`","title":"Duty"}`)
	if code, raw := e.give(t, "alice", "", annaKey); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	in, out := json.RawMessage(ask(page1)), json.RawMessage(`{"items":[{"url":"`+page1+`","state":"read","text":"`+pageMark+`"}]}`)
	e.model.Steps = [][]driver.StepEvent{{
		{Kind: driver.ModelCallStarted, ID: "m1", Call: &driver.ModelCall{Messages: []driver.CallMessage{{Role: "user", Source: driver.SourceInput, Text: "{}"}}}},
		{Kind: driver.ModelCallEnded, ID: "m1", Call: &driver.ModelCall{}},
		{Kind: driver.ToolCalled, ID: "c1", Tool: run.LinksTool, Input: in},
		{Kind: driver.ToolAnswered, ID: "c1", Tool: run.LinksTool, Output: out},
		{Kind: driver.ModelCallStarted, ID: "m2", Call: &driver.ModelCall{Messages: []driver.CallMessage{{Role: "tool", Source: driver.SourceTool, ToolCallID: "c1", Text: string(out)}}}},
		{Kind: driver.ModelCallEnded, ID: "m2", Call: &driver.ModelCall{}},
	}}
	a, raw := e.say(t, "builder", "alice", page1, ask(page1))
	if len(a.Items) != 1 || !strings.Contains(a.Items[0].Text, "PAGEMARK") || a.Items[0].Hidden != 1 || strings.Contains(raw, "glpat-") || strings.Contains(raw, "anna-key") {
		t.Fatalf("read: %s", raw)
	}
	rows, err := e.pool.Query(tenant.Background(), `SELECT table_name, column_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND data_type IN ('text', 'jsonb', 'json', 'bytea', 'ARRAY') ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	var cols [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	rows.Close()
	var text []string
	ctx := tenant.System(tenant.Background(), tenant.Startup)
	for _, c := range cols {
		for _, mark := range []string{"PAGEMARK", "anna-key-MARK", "glpat-Zx9"} {
			var n int
			// a bytea is looked at as its escaped text: the marks are plain ASCII
			if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM "`+c[0]+`" t WHERE CASE WHEN pg_typeof(t."`+c[1]+`")::text = 'bytea'
				THEN encode(t."`+c[1]+`"::text::bytea, 'escape') ELSE t."`+c[1]+`"::text END LIKE $1`, "%"+mark+"%").Scan(&n); err != nil {
				t.Fatalf("%v: %v", c, err)
			}
			if n > 0 {
				text = append(text, c[0]+"."+c[1]+" "+mark)
			}
		}
	}
	var inFile int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_files WHERE convert_from(data, 'UTF8') LIKE '%PAGEMARK%' AND convert_from(data, 'UTF8') NOT LIKE '%glpat-%' AND convert_from(data, 'UTF8') NOT LIKE '%anna-key%'
		AND message_seq IS NOT NULL AND uploaded_by = 'alice' AND read_by = $1`, e.alice).Scan(&inFile); err != nil || inFile != 1 {
		t.Errorf("the copy: %d %v", inFile, err)
	}
	if !slices.Equal(text, []string{"conversation_files.data PAGEMARK"}) {
		t.Errorf("the marks are in %v", text)
	}
	var steps int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM run_step_bodies WHERE output LIKE '%not kept here%'`).Scan(&steps); err != nil || steps != 1 {
		t.Errorf("the journal says what is left out: %d %v", steps, err)
	}
}

// The card of what was read stays when the answer after it is refused and the model answers anew, and one card stands
// for the same addresses asked twice.
func TestReadLinkCardStays(t *testing.T) {
	e := newLinkEnv(t, `{"text":"`+pageMark+`","title":"Duty"}`)
	called := func(id string) []driver.StepEvent {
		return []driver.StepEvent{{Kind: driver.ToolCalled, ID: id, Tool: run.LinksTool, Input: json.RawMessage(ask(page1))},
			{Kind: driver.ToolAnswered, ID: id, Tool: run.LinksTool, Output: json.RawMessage(`{"items":[{"url":"` + page1 + `","state":"read","text":"` + pageMark + `"}]}`)}}
	}
	e.model.Steps = [][]driver.StepEvent{append(called("c1"), called("c2")...)}
	e.model.Outputs = []string{`{"words":"no reply"}`, `{"reply":"ok"}`}
	code, out := call(t, e.env, "POST", "/v1/objects/"+e.object["builder"]+"/conversations/"+e.conv["builder"]+"/messages", "alice", map[string]any{"message_id": "m1", "text": page1})
	if code >= 300 {
		t.Fatalf("%d %v", code, out)
	}
	if s := waitStatus(t, e.env, out["run_id"].(string)); s != run.StatusOK || e.model.CallCount() != 2 {
		t.Fatalf("%s after %d answers", s, e.model.CallCount())
	}
	var cards []string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT array_agg(p ->> 'id') FROM conversation_messages m, jsonb_array_elements(m.parts) p WHERE m.run_id = $1 AND p ->> 'tool' = $2`,
		out["run_id"], run.LinksTool).Scan(&cards); err != nil || !slices.Equal(cards, []string{"c2"}) {
		t.Errorf("cards: %v %v", cards, err)
	}
}

// A long text comes in parts, by the bound of one answer and of a run.
func TestReadLinkParts(t *testing.T) {
	long := strings.Repeat("жук ", 60_000) // 420 000 bytes
	b, _ := json.Marshal(map[string]string{"text": long, "title": "Long"})
	e := newLinkEnv(t, string(b))
	if code, raw := e.give(t, "alice", "", annaKey); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	e.model.ToolCalls = [][]stub.ToolCall{{{Tool: run.LinksTool, Args: ask(page1)}, {Tool: run.LinksTool, Args: `{"urls":["` + page1 + `"],"offset":65536}`}, {Tool: run.LinksTool, Args: `{"urls":["` + page1 + `"],"offset":1}`},
		{Tool: run.LinksTool, Args: `{"urls":["` + page1 + `"],"offset":131072}`}, {Tool: run.LinksTool, Args: `{"urls":["` + page1 + `"],"offset":196608}`}, {Tool: run.LinksTool, Args: `{"urls":["` + page1 + `"],"offset":199999}`}}}
	e.model.Outputs = []string{`{"reply":"ok"}`}
	code, out := call(t, e.env, "POST", "/v1/objects/"+e.object["builder"]+"/conversations/"+e.conv["builder"]+"/messages", "alice", map[string]any{"message_id": "m1", "text": page1})
	if code >= 300 {
		t.Fatalf("%d %v", code, out)
	}
	if s := waitStatus(t, e.env, out["run_id"].(string)); s != run.StatusOK {
		t.Fatal(s)
	}
	got, parts := "", []int{}
	for i, raw := range e.model.ToolResults[0] {
		var a linkAnswer
		if i == 2 {
			if !strings.Contains(raw, "no such offset") {
				t.Errorf("an offset inside a letter: %.200s", raw)
			}
			continue
		}
		if err := json.Unmarshal([]byte(raw), &a); err != nil || len(a.Items) != 1 {
			t.Fatalf("%d: %.300s", i, raw)
		}
		got += a.Items[0].Text
		parts = append(parts, len(a.Items[0].Text))
	}
	if !strings.HasPrefix(long, got) || len(got) > 200_000 || len(got) < 199_990 || !slices.Contains(parts, 0) || e.wiki.Count("get_page") != 1 {
		t.Errorf("parts %v, %d bytes, %d calls", parts, len(got), e.wiki.Count("get_page"))
	}
}

// A text read by an address goes into the knowledge word for word, and its first line says where it was read and in
// which version; a list of files is no knowledge.
func TestReadLinkKnowledge(t *testing.T) {
	text := "# Duty\r\n\r\nline  with spaces \t\nlast"
	b, _ := json.Marshal(map[string]any{"text": text, "title": "Duty\nrules", "version": 7})
	e := newLinkEnv(t, string(b))
	if code, raw := e.give(t, "alice", "", annaKey); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	e.tree = func(map[string]any) (json.RawMessage, error) {
		return json.RawMessage(`{"items":[{"id":"x","type":"blob","path":"a"}]}`), nil
	}
	a, raw := e.say(t, "builder", "alice", page1+" https://wiki.example.com/team/pack", ask(page1, "https://wiki.example.com/team/pack"))
	if len(a.Items) != 2 {
		t.Fatal(raw)
	}
	// the status of a run, "unsaved" when its answer was kept without its changes
	kept := func(id string) string {
		s := waitStatus(t, e.env, id)
		var why string
		if _ = e.pool.QueryRow(tenant.Background(), `SELECT error FROM runs WHERE id = $1`, id).Scan(&why); why != "" {
			t.Logf("%s: %s", s, why)
			if s == run.StatusOK {
				return "unsaved"
			}
		}
		return s
	}
	put := func(file string) string {
		e.model.Outputs = append(e.model.Outputs, `{"reply":"ok","state_ops":[{"op":"put","field":"package","id":"knowledge/duty.md","value":{"path":"knowledge/duty.md"},"from":{"file":"`+file+`"}}]}`)
		code, out := call(t, e.env, "POST", "/v1/objects/"+e.object["builder"]+"/conversations/"+e.conv["builder"]+"/messages", "alice", map[string]any{"message_id": uuid.NewString(), "text": "keep it"})
		if code >= 300 {
			t.Fatalf("%d %v", code, out)
		}
		return kept(out["run_id"].(string))
	}
	if s := put(a.Items[1].File); s == run.StatusOK {
		t.Error("a list of files went into the knowledge")
	}
	e.model.Outputs = e.model.Outputs[:0]
	for range e.model.CallCount() {
		e.model.Outputs = append(e.model.Outputs, "{}")
	}
	if s := put(a.Items[0].File); s != run.StatusOK {
		t.Fatalf("put: %s", s)
	}
	var got string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT p ->> 'content' FROM objects o, jsonb_array_elements(o.state -> 'package') p WHERE o.id = $1 AND p ->> 'path' = 'knowledge/duty.md'`, e.object["builder"]).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "Source: Duty rules, " + page1 + ", version 7, " + time.Now().UTC().Format(time.DateOnly) + "\n\n" + text; got != want {
		t.Errorf("the knowledge:\n%q\n%q", got, want)
	}
	// under the line that says where a text was read it is that text: a change by hand takes the line away
	op := func(ops string) string {
		e.model.Outputs = e.model.Outputs[:0]
		for range e.model.CallCount() + 3 { // an answer that is refused is given again
			e.model.Outputs = append(e.model.Outputs, `{"reply":"ok","state_ops":[`+ops+`]}`)
		}
		code, out := call(t, e.env, "POST", "/v1/objects/"+e.object["builder"]+"/conversations/"+e.conv["builder"]+"/messages", "alice", map[string]any{"message_id": uuid.NewString(), "text": "change it"})
		if code >= 300 {
			t.Fatalf("%d %v", code, out)
		}
		return kept(out["run_id"].(string))
	}
	const change = `{"op":"edit","field":"package","id":"knowledge/duty.md","old":"last","new":"first"}`
	line, _, _ := strings.Cut(got, "\n")
	gone, _ := json.Marshal(map[string]string{"op": "edit", "field": "package", "id": "knowledge/duty.md", "old": line + "\n\n", "new": ""})
	if s := op(change); s != "unsaved" {
		t.Errorf("a copy changed by hand: %s", s)
	}
	if s := op(`{"op":"put","field":"package","id":"knowledge/new.md","value":{"path":"knowledge/new.md","content":"Source: Duty, ` + page1 + `, version 9, 2026-01-01\n\nmade up"}}`); s != "unsaved" {
		t.Errorf("a made-up source: %s", s)
	}
	var files string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT string_agg(p ->> 'content', '') FROM objects o, jsonb_array_elements(o.state -> 'package') p WHERE o.id = $1`, e.object["builder"]).Scan(&files); err != nil ||
		!strings.Contains(files, got) || strings.Contains(files, "made up") {
		t.Errorf("a refused change is in the draft: %v %q", err, files)
	}
	if s := op(change + "," + string(gone)); s != run.StatusOK {
		t.Errorf("a change without the line: %s", s)
	}
}

// A repository is listed to its end, whatever the server says of its pages; its files are read by the link to it, and
// nothing beside it is.
func TestReadLinkList(t *testing.T) {
	e := newLinkEnv(t, `{"text":"`+pageMark+`","title":"file"}`)
	for who, k := range map[string]string{"alice": annaKey, "bob": borisKey} {
		if code, raw := e.give(t, who, "", k); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
	}
	all := []string{"docs/", "docs/a b.md", "docs/c#1.md", "rules/", "rules/one.md", "rules/two.md", "run.py"}
	var asked []string
	e.tree = func(args map[string]any) (json.RawMessage, error) {
		after, _ := args["after"].(string)
		dir, _ := args["dir"].(string)
		asked = append(asked, dir+"<"+after)
		if args["repo"] != "team/pack" {
			return nil, &driver.ToolError{Text: "no such repository"}
		}
		items := []map[string]string{}
		for _, p := range all {
			if len(items) < 3 && "id-"+p > after && strings.HasPrefix(p, dir) {
				kind := "blob"
				if strings.HasSuffix(p, "/") {
					kind = "tree"
				}
				items = append(items, map[string]string{"id": "id-" + p, "type": kind, "path": strings.TrimSuffix(p, "/")})
			}
		}
		return json.Marshal(map[string]any{"items": items, "note": "this is the last page"})
	}
	const repo = "https://wiki.example.com/team/pack"
	a, raw := e.say(t, "builder", "alice", "our pack: "+repo, ask(repo))
	if len(a.Items) != 1 || a.Items[0].State != run.LinkList || a.Items[0].Text != "docs/a b.md\ndocs/c#1.md\nrules/one.md\nrules/two.md\nrun.py" ||
		a.Items[0].Title != "team/pack" || !strings.Contains(raw, `"files":5`) || strings.Contains(raw, "incomplete") || !strings.Contains(raw, repo+"/-/file/{item}") {
		t.Fatalf("the list: %s", raw)
	}
	if len(asked) != 3 {
		t.Errorf("pages: %v", asked)
	}
	state := func(who, text string, urls ...string) string {
		t.Helper()
		a, raw := e.say(t, "builder", who, text, ask(urls...))
		if len(a.Items) != len(urls) {
			t.Fatalf("%s", raw)
		}
		var out []string
		for _, i := range a.Items {
			out = append(out, i.State)
		}
		return strings.Join(out, " ")
	}
	// the files of the list, however their addresses are escaped
	if s := state("alice", "take what you need", repo+"/-/file/rules/one.md", repo+"/-/file/docs/a%20b.md", repo+"/-/file/docs/a b.md", repo+"/-/file/docs/c%231.md"); s != "read read read read" {
		t.Errorf("files of the list: %s", s)
	}
	if s := state("alice", "go on", repo+"/-/file/secret.md", "https://wiki.example.com/team/other/-/file/run.py", repo+"/-/file/rules", "https://wiki.example.com/team/other", repo+"/-/file/rules/one.md/x"); s != "not_given not_given not_given not_given not_given" {
		t.Errorf("beside the list: %s", s)
	}
	// the list was read for alice: it lets nobody else read by their key
	if s := state("bob", "and this one", repo+"/-/file/run.py"); s != run.LinkNotGiven {
		t.Errorf("the list of another person: %s", s)
	}
	asked = nil
	if a, raw := e.say(t, "builder", "bob", repo+"/-/dir/rules", ask(repo+"/-/dir/rules")); len(a.Items) != 1 || a.Items[0].Text != "rules/one.md\nrules/two.md" || a.Items[0].Title != "team/pack/rules" {
		t.Errorf("a folder: %s", raw)
	}
	if s := state("alice", "https://wiki.example.com/team/none", "https://wiki.example.com/team/none"); s != run.LinkNotOpened {
		t.Errorf("no such repository: %s", s)
	}
	if s := state("alice", repo+"/-/issues/4", repo+"/-/issues/4"); s != run.LinkUnsupported {
		t.Errorf("another kind of address: %s", s)
	}
	// a server that repeats its page is not asked for ever, and the list says that it is not whole
	n := 0
	e.tree = func(map[string]any) (json.RawMessage, error) {
		n++
		return json.RawMessage(`{"items":[{"id":"x","type":"blob","path":"a"},{"id":"y","type":"blob","path":"b"},{"id":"z","type":"blob","path":"c"}]}`), nil
	}
	if a, raw := e.say(t, "builder", "alice", "https://wiki.example.com/team/loop", ask("https://wiki.example.com/team/loop")); len(a.Items) != 1 || a.Items[0].Text != "a\nb\nc" || !strings.Contains(raw, `"incomplete":true`) || n != 2 {
		t.Errorf("a page that repeats, %d calls: %s", n, raw)
	}
	in := string(e.model.InputAt(e.model.CallCount() - 1))
	if !strings.Contains(in, `"list": true`) {
		t.Errorf("the input: %.600s", in)
	}
}

// Links are read with the key the person chose: a second key changes nothing, one that is refused gives way to no
// other, and when the chosen one is gone and several are left the person is asked.
func TestLinkKeyChosen(t *testing.T) {
	e := newLinkEnv(t, `{"text":"as {key}","title":"Duty"}`)
	fresh := `{"urls":["` + page1 + `"],"fresh":true}`
	read := func() string {
		t.Helper()
		a, raw := e.say(t, "builder", "alice", page1, fresh)
		if len(a.Items) != 1 {
			t.Fatalf("%s", raw)
		}
		return strings.TrimSpace(a.Items[0].State + " " + a.Items[0].Text)
	}
	give := func(name, k string) string {
		t.Helper()
		code, raw := e.give(t, "alice", name, k)
		var it accesses.KeyItem
		if err := json.Unmarshal([]byte(raw), &it); code != 200 || err != nil {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		return it.ID
	}
	choose := func(who, id string) (int, string) {
		return rawCall(t, e.env, "PUT", "/v1/me/systems/wiki", who, map[string]string{"key": id})
	}
	must := func(method, path string, body any, want int) {
		t.Helper()
		if code, raw := rawCall(t, e.env, method, path, "alice", body); code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
	}
	anna := give("Mine", annaKey)
	if got := read(); got != "read as anna" {
		t.Fatalf("the only key: %s", got)
	}
	boris := give("Service", borisKey)
	if got := read(); got != "read as anna" || e.reads(t, "alice").Key.ID != anna {
		t.Errorf("with a second key: %s", got)
	}
	if code, raw := choose("bob", boris); code != 404 || !strings.Contains(raw, "key_unknown") {
		t.Errorf("the key of somebody else: %d %s", code, raw)
	}
	if code, raw := choose("alice", "nothing"); code != 400 {
		t.Errorf("no key: %d %s", code, raw)
	}
	if code, raw := choose("alice", boris); code != 200 || !strings.Contains(raw, `"name":"Service"`) {
		t.Fatalf("chosen: %d %s", code, raw)
	}
	if got := read(); got != "read as boris" {
		t.Errorf("the chosen one: %s", got)
	}
	if code, raw := rawCall(t, e.env, "GET", "/v1/me/keys", "alice", nil); code != 200 || strings.Count(raw, `"links":true`) != 1 {
		t.Errorf("the list of the keys says which one reads links: %d %s", code, raw)
	}
	var chosen string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT target || ' ' || (details ->> 'key') FROM audit_log WHERE action = 'link_key.set'`).Scan(&chosen); err != nil || chosen != "system:wiki "+boris {
		t.Errorf("the audit of the choice: %s %v", chosen, err)
	}

	// refused at a link: its agents stop too, and the other key does not take its place
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO system_connections (agent, system, owner_account, address, state, set_by, key_id) VALUES ('nosy', 'wiki', $1, 'https://wiki.example.com', 'ok', $1, $2)`, e.alice, boris); err != nil {
		t.Fatal(err)
	}
	e.wiki.SetMode("401")
	if got := read(); got != run.LinkRefused {
		t.Errorf("refused: %s", got)
	}
	e.wiki.SetMode("ok")
	var state string
	if err := e.pool.QueryRow(ctx, `SELECT state FROM system_connections WHERE agent = 'nosy'`).Scan(&state); err != nil || state != "refused" {
		t.Errorf("its agent: %s %v", state, err)
	}
	if got := read(); got != run.LinkRefused {
		t.Errorf("another key took the place of a refused one: %s", got)
	}
	if code, raw := choose("alice", boris); code != 422 || !strings.Contains(raw, "key_unfit") {
		t.Errorf("a refused key is chosen: %d %s", code, raw)
	}

	// gone: the only one left reads, of several the person chooses
	third := give("Third", annaKey)
	must("DELETE", "/v1/me/keys/"+boris, nil, 204)
	if got := read(); got != run.LinkNoKey || e.reads(t, "alice").State != accesses.LinkChoose {
		t.Errorf("two are left and none is chosen: %s", got)
	}
	must("DELETE", "/v1/me/keys/"+third, nil, 204)
	if got := read(); got != "read as anna" {
		t.Errorf("one is left: %s", got)
	}
	// an administrator takes it back: links are closed with it
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/organization/keys/"+anna, "cli-token", nil); code != 204 {
		t.Fatalf("taken back: %d %s", code, raw)
	}
	if got := read(); got != run.LinkNoKey {
		t.Errorf("after an administrator took it back: %s", got)
	}
}

// unauthorized is a system that refuses the key of a call.
type unauthorized struct{ error }

func (unauthorized) Unauthorized() bool { return true }

// A refusal of a value that was replaced while the call was under way marks nothing: the new one works.
func TestLinkRefusedLate(t *testing.T) {
	e := newLinkEnv(t, `{"text":"x","title":"Duty"}`)
	if code, raw := e.give(t, "alice", "", annaKey); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	const repo = "https://wiki.example.com/team/pack"
	id := e.reads(t, "alice").Key.ID
	e.tree = func(map[string]any) (json.RawMessage, error) {
		if code, raw := rawCall(t, e.env, "PUT", "/v1/me/keys/"+id, "alice", key(annaKey)); code != 200 {
			t.Errorf("replaced: %d %s", code, raw)
		}
		return nil, unauthorized{errors.New("401")}
	}
	if a, raw := e.say(t, "builder", "alice", repo, ask(repo)); len(a.Items) != 1 || a.Items[0].State != run.LinkRefused {
		t.Errorf("%s", raw)
	}
	if r := e.reads(t, "alice"); r.State != "ok" {
		t.Errorf("the new value is marked by the refusal of the old one: %+v", r)
	}
}

// An address in a long text pasted into a message was given by the person as one in the message; an address inside a file
// of theirs was not.
func TestReadLinkFromPastedText(t *testing.T) {
	e := newLinkEnv(t, `{"text":"`+pageMark+` (as {key})","title":"Duty rules","version":7}`)
	if code, raw := e.give(t, "alice", "", annaKey); code >= 300 {
		t.Fatalf("the key: %d %s", code, raw)
	}
	files := "/v1/objects/" + e.object["builder"] + "/conversations/" + e.conv["builder"]
	send := func(query string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+files+"/files?"+query, strings.NewReader(strings.Repeat("The rules of the duty.\n", 20)+page1+"\n"))
		authorize(e.env, req, "alice")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var f struct {
			ID     string `json:"id"`
			Pasted bool   `json:"pasted"`
		}
		if err := json.NewDecoder(res.Body).Decode(&f); err != nil || res.StatusCode != http.StatusCreated || f.Pasted != strings.Contains(query, "pasted=1") {
			t.Fatalf("upload: %d %+v %v", res.StatusCode, f, err)
		}
		e.model.ToolCalls = append(e.model.ToolCalls, []stub.ToolCall{{Tool: run.LinksTool, Args: ask(page1)}})
		e.model.Outputs = append(e.model.Outputs, `{"reply":"ok"}`)
		n := e.model.CallCount()
		code, out := call(t, e.env, "POST", files+"/messages", "alice", map[string]any{"message_id": uuid.NewString(), "text": "read it", "parts": []map[string]any{{"type": "file", "id": f.ID}}})
		if code != http.StatusAccepted {
			t.Fatalf("message: %d %v", code, out)
		}
		if s := waitStatus(t, e.env, out["run_id"].(string)); s != run.StatusOK {
			t.Fatalf("run: %s", s)
		}
		var a linkAnswer
		_ = json.Unmarshal([]byte(e.model.ToolResults[n][0]), &a)
		if len(a.Items) != 1 {
			t.Fatalf("answer: %s", e.model.ToolResults[n][0])
		}
		return a.Items[0].State
	}
	if s := send("name=rules.txt"); s != run.LinkNotGiven {
		t.Errorf("an address in a file: %s", s)
	}
	if s := send("name=pasted.txt&pasted=1"); s != run.LinkRead {
		t.Errorf("an address in a pasted text: %s", s)
	}
}
