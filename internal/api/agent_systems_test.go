package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

const (
	annaKey  = "anna-key-MARK-0123456789"
	borisKey = "boris-key-MARK-0123456789"
)

// systemEnv is an installation with the system tracker and a gateway that serves the same functions, where
// alice owns agent sorter: it reads issues and assigns them.
type systemEnv struct {
	env
	srv        *testmcp.Server
	systems    *accesses.Systems
	guard      *tools.Guard
	live       *integration.Live
	alice, bob uuid.UUID
	ch         *stub.Channel
	// direct dials a system the core reaches itself.
	direct *tools.SystemFactory
	file   string
}

func newSystemEnv(t *testing.T, more string) systemEnv {
	t.Helper()
	return newSystemEnvWith(t, more, run.ConnShadow, nil, nil)
}

// newSystemEnvWith runs the engine over the guard when there is a model; back wraps the clients of the server.
func newSystemEnvWith(t *testing.T, more, status string, model *stub.Model, back func(tools.Backend) tools.Backend) systemEnv {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice, bob := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice"), testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	p := run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act", Action: "tracker.assign_issue",
		Tools: []string{"tracker.get_issue"}, Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}}},
		Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort"}, Status: status, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw",
			Event: &eventmap.Spec{Input: map[string]eventmap.Field{"issue_key": {Path: "$.issue.key"}}, ObjectKey: []eventmap.Part{{Path: "$.issue.key"}}}}}}}}
	b, _ := json.Marshal(p)
	for name, owner := range map[string]uuid.UUID{"sorter": alice, "helper": bob} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: name, Team: "t", OwnerID: owner}, "1.0.0", "sha", b); err != nil {
			t.Fatal(err)
		}
	}
	e := systemEnv{alice: alice, bob: bob, direct: new(tools.SystemFactory)}
	direct := e.direct
	schema := map[string]any{"type": "object", "properties": map[string]any{"issue_key": map[string]any{"type": "string"}}}
	e.srv = testmcp.Start(t, testmcp.Config{Read: []string{"list_projects", "get_issue", "whoami", "get_channel"}, Mutating: []string{"assign_issue", "delete_issue", "post_message"}, Header: "X-Tracker-Token",
		Keys:    map[string]string{"anna": annaKey, "boris": borisKey},
		Schemas: map[string]map[string]any{"get_issue": schema, "assign_issue": schema},
		Answers: map[string]string{"list_projects": `[{"key":"OPS"},{"key":"OPS-1","name":"The printer"}]`, "whoami": `{"login":"{key}"}`, "get_issue": `{"summary":"seen by {key}"}`, "assign_issue": `{"key":"OPS-1"}`, "get_channel": `{"display_name":"Duty"}`}})
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
systems:
  - name: tracker
    title: Tracker
    mcp: {url: "` + e.srv.URL + `"}
    addresses: ["https://tracker.example.com"]
    auto: true
` + more + `    auth:
      fields: [{name: key, secret: true}]
      headers: [{name: X-Tracker-Token, value: "{key}"}, {name: X-Tracker-Url, value: "{address}"}]
    check: {function: list_projects, expect: "$[0].key"}
    acts_as: {function: whoami, path: "$.login"}
    functions:
      list_projects: {title: "List projects", effect: read}
      whoami: {title: "Whose key it is", effect: read}
      get_issue: {title: "Read an issue", effect: read}
      assign_issue: {title: "Assign an issue", effect: change, undo: true, target: issue_key, expect: "$.key"}
      get_channel: {title: "Read a channel", effect: read}
      post_message: {title: "Write a message", effect: change, expect: "$.id", recipient: {arg: channel_id, lookup: {function: get_channel, arg: channel_id, path: "$.display_name"}}}
`
	e.file = file
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	values, err := secret.NewValues(pool, bytes.Repeat([]byte{7}, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	masker := secret.NewSet(nil)
	store, _ := secret.NewStore(secret.StoreConfig{Values: values, Masker: masker})
	if e.live, err = integration.NewLive(ctx, pool, store, nil); err != nil {
		t.Fatal(err)
	}
	dial := func(y *integration.System, address string, h map[string]string) (tools.Backend, error) {
		if y.URL == "" {
			return (*direct)(y, address, h)
		}
		client, err := accesses.ServerClient(y, "")
		if err != nil {
			return nil, err
		}
		b, err := mcp.NewBackend(mcp.BackendConfig{URL: y.URL, Headers: h, Origin: y.Origin, HTTP: client})
		if err != nil || back == nil {
			return b, err
		}
		return back(b), nil
	}
	e.systems = &accesses.Systems{Pool: pool, Values: values, Store: store, Live: e.live.Snapshot, Dial: dial, Sync: e.live.Sync,
		Mask: func(ctx context.Context, s string) string { return masker.In(ctx).String(s) }}
	e.guard = tools.New(tools.Config{Live: e.live, Store: store, Masker: masker, Systems: dial, Connections: e.systems})
	if model == nil {
		model = &stub.Model{}
	}
	drv, _, ch, _ := stub.Set(model)
	drv.Tools, e.ch = e.guard, ch
	eng, err := run.New(pool, drv, run.Config{ScheduleInterval: -1, PublicURL: "https://charter.example.com", RetryPolicy: soonRetry{},
		FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond, OrgStopInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	eng.SetSystems(e.systems)
	if back != nil {
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
			defer cancel()
			_ = eng.StopAndCancel(ctx)
		})
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	s := &api.Server{Pool: pool, Engine: eng, Tokens: map[string]string{"cli-token": "lead"}, Platform: map[string]bool{"lead": true}, Values: values, Log: slog.Default(),
		Live: e.live, Systems: e.systems, OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(srv.Close)
	e.env = env{srv: srv, pool: pool, s: s, people: map[string]string{"alice": testdb.Session(t, pool, alice), "bob": testdb.Session(t, pool, bob)}}
	return e
}

type systemView struct {
	Code, Error, State, ActsAs, Address, Digest string
	Functions                                   []struct{ Name, State, Mode, Reason string }
}

func (e systemEnv) do(t *testing.T, method, path, who string, body any) (int, systemView, string) {
	t.Helper()
	code, raw := rawCall(t, e.env, method, "/v1/agents/"+path, who, body)
	if strings.Contains(raw, "MARK") || strings.Contains(raw, e.srv.URL) {
		t.Fatalf("%s %s as %s shows the key or the server: %s", method, path, who, raw)
	}
	var v systemView
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	b, _ := json.Marshal(map[string]any{"Code": m["code"], "Error": m["error"], "State": m["state"], "ActsAs": m["acts_as"], "Address": m["address"], "Digest": m["digest"], "Functions": m["functions"]})
	_ = json.Unmarshal(b, &v)
	return code, v, raw
}

func (v systemView) of(fn string) string {
	for _, f := range v.Functions {
		if f.Name == fn {
			return f.State + ":" + f.Mode
		}
	}
	return ""
}

func (e systemEnv) read(agent string, owner uuid.UUID) (string, error) {
	out, err := e.guard.Call(tenant.Background(), driver.ToolScope{RunID: uuid.NewString(), Agent: agent, Owner: owner, Via: driver.ViaLoop, Declared: []string{"tracker.get_issue"}},
		"tracker.get_issue", json.RawMessage(`{"issue_key":"OPS-1"}`))
	return string(out), err
}

func key(k string) map[string]any { return map[string]any{"fields": map[string]string{"key": k}} }

// another is a key of another account, as its owner says.
func another(k string) map[string]any {
	return map[string]any{"fields": map[string]string{"key": k}, "account": "other"}
}

var both = map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "auto"}}

// The owner enters a key, sees what the agent asks for, agrees, and the agent reads with that key. Before the
// word of the owner, and after they take it back, nothing goes.
func TestAgentSystem(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	const at = "sorter/systems/tracker"
	if code, v, _ := e.do(t, "GET", at, "alice", nil); code != 200 || v.State != "no_access" || v.of("get_issue") != "needs_consent:" || len(v.Functions) != 2 {
		t.Fatalf("before: %d %+v", code, v)
	}
	// who may: not a stranger, not the platform for the owner, not a token
	if code, _, _ := e.do(t, "GET", at, "bob", nil); code != http.StatusNotFound {
		t.Errorf("a stranger sees it: %d", code)
	}
	if code, v, _ := e.do(t, "PUT", at, "cli-token", key(annaKey)); code != http.StatusForbidden || v.Code != "owner_only" {
		t.Errorf("the platform enters a key for the owner: %d %+v", code, v)
	}
	// keys that are not kept
	for name, tc := range map[string]struct {
		body map[string]any
		code int
		want string
	}{
		"wrong":     {key("wrong-key-MARK-012345678"), 422, "not_accepted"},
		"short":     {key("short"), 422, "too_short"},
		"two lines": {key("anna-key-MARK\n0123456789"), 422, "fields"},
		"no field":  {map[string]any{"fields": map[string]string{}}, 422, "fields"},
		"address":   {map[string]any{"address": "https://evil.example.com", "fields": map[string]string{"key": annaKey}}, 422, "address_unknown"},
	} {
		if code, v, _ := e.do(t, "PUT", at, "alice", tc.body); code != tc.code || v.Code != tc.want {
			t.Errorf("%s: %d %+v", name, code, v)
		}
	}
	if _, _, raw := e.do(t, "PUT", at, "alice", key("wrong-key-MARK-012345678")); strings.Contains(raw, `"detail"`) {
		t.Errorf("a server that says 401 has no words of its own: %s", raw)
	}
	e.srv.SetMode("off")
	if code, v, _ := e.do(t, "PUT", at, "alice", key(annaKey)); code != http.StatusBadGateway || v.Code != "check_failed" {
		t.Errorf("a silent server: %d %+v", code, v)
	}
	e.srv.SetMode("ok")
	var n int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM system_connections`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a key that was not proved is kept: %d %v", n, err)
	}
	code, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 || v.State != "ok" || v.ActsAs != "anna" || v.Address != "https://tracker.example.com" || v.of("get_issue") != "needs_consent:" || v.Digest == "" {
		t.Fatalf("enter: %d %+v", code, v)
	}
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "has not agreed") {
		t.Fatalf("a read before the word of the owner: %v", err)
	}
	// the agreement: of a person, to what they saw, to what the agent asks for
	agree := func(who, digest string, fns map[string]any) (int, systemView) {
		c, v, _ := e.do(t, "POST", at+"/consent", who, map[string]any{"digest": digest, "functions": fns})
		return c, v
	}
	if c, x := agree("alice", "sha256:old", both); c != http.StatusConflict || x.Code != "stale" {
		t.Errorf("stale: %d %+v", c, x)
	}
	if c, x := agree("alice", v.Digest, map[string]any{"whoami": map[string]any{}}); c != 422 || x.Code != "function_unknown" {
		t.Errorf("a function nobody asked for: %d %+v", c, x)
	}
	if c, _ := agree("cli-token", v.Digest, both); c != http.StatusForbidden {
		t.Errorf("a token agrees: %d", c)
	}
	if c, x := agree("alice", v.Digest, both); c != 200 || x.of("get_issue") != "ok:" || x.of("assign_issue") != "ok:auto" {
		t.Fatalf("agree: %d %+v", c, x)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "seen by anna") {
		t.Fatalf("read: %s %v", out, err)
	}
	// a wrong key does not take the place of the one that works
	if c, x, _ := e.do(t, "PUT", at, "alice", key("wrong-key-MARK-012345678")); c != 422 || x.Code != "not_accepted" {
		t.Errorf("wrong over good: %d %+v", c, x)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "anna") {
		t.Fatalf("after a wrong key: %s %v", out, err)
	}
	// a key of another account is told before anything is written, and then waits for a new word of the owner
	if c, x, raw := e.do(t, "PUT", at, "alice", key(borisKey)); c != http.StatusConflict || x.Code != "account_changed" || !strings.Contains(raw, `"was":"anna"`) || !strings.Contains(raw, `"now":"boris"`) {
		t.Fatalf("another account: %d %+v %s", c, x, raw)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "anna") {
		t.Fatalf("after the question: %s %v", out, err)
	}
	c, x, raw := e.do(t, "PUT", at, "alice", another(borisKey))
	if c != 200 || x.of("get_issue") != "needs_consent:" || x.ActsAs != "boris" || !strings.Contains(raw, `"held_reason":"other_account"`) {
		t.Fatalf("new key: %d %+v", c, x)
	}
	if _, err := e.read("sorter", e.alice); err == nil {
		t.Fatal("the agent goes with another account before its owner agrees")
	}
	if c, y, _ := e.do(t, "POST", at+"/check", "alice", nil); c != 200 || y.of("get_issue") != "needs_consent:" {
		t.Fatalf("a check of the key gives the rights back: %d %+v", c, y)
	}
	if c, x = agree("alice", x.Digest, both); c != 200 || x.of("get_issue") != "ok:" {
		t.Fatalf("agree anew: %d %+v", c, x)
	}
	if out, err := e.read("sorter", e.alice); err != nil || !strings.Contains(out, "boris") {
		t.Fatalf("with a new key: %s %v", out, err)
	}
	// taken back: at once, and an access of the file does not take its place
	if c, _, _ := e.do(t, "DELETE", at, "alice", nil); c != http.StatusNoContent {
		t.Fatalf("revoke: %d", c)
	}
	calls := e.srv.Count("get_issue")
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "taken back") || e.srv.Count("get_issue") != calls {
		t.Fatalf("a read after it was taken back: %v", err)
	}
	if c, x, _ := e.do(t, "GET", at, "alice", nil); c != 200 || x.State != "revoked" || x.of("get_issue") != "needs_consent:" {
		t.Errorf("revoked: %d %+v", c, x)
	}
	var left int
	if err := e.pool.QueryRow(tenant.System(tenant.Background(), tenant.Installation), `SELECT count(*) FROM secret_values WHERE name LIKE 'key-%'`).Scan(&left); err != nil || left != 2 {
		t.Errorf("%d keys left %v: a key is of the person and not of the agent", left, err)
	}
	// the key is nowhere the core writes
	var trail string
	if err := e.pool.QueryRow(tenant.System(tenant.Background(), tenant.Installation),
		`SELECT coalesce((SELECT string_agg(a::text, ' ') FROM audit_log a), '') || coalesce((SELECT string_agg(c::text, ' ') FROM system_connections c), '')`).Scan(&trail); err != nil ||
		strings.Contains(trail, "MARK") || strings.Count(trail, "access.set") == 0 || strings.Count(trail, "access.consented") == 0 || strings.Count(trail, "access.revoked") == 0 {
		t.Errorf("audit: %v, key in it %v", err, strings.Contains(trail, "MARK"))
	}
}

// What is agreed for the draft of an agent that works waits for its version; the key is one for both. An agent
// that changes hands loses the key and the agreement.
func TestAgentSystemDraftAndTransfer(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	live := accesses.SystemTarget{Agent: "sorter", Owner: e.alice, System: "tracker", Functions: []string{"get_issue"}}
	it, err := e.systems.Enter(ctx, by, e.alice, live, "", map[string]string{"key": annaKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.systems.Agree(ctx, by, live, it.Digest, map[string]accesses.Choice{"get_issue": {}}); err != nil {
		t.Fatal(err)
	}
	draft := live
	draft.Object, draft.Live, draft.Functions = uuid.New(), true, []string{"assign_issue", "get_issue"}
	draft.Origins = map[string][]string{"assign_issue": {"main/tickets: $.issue.key"}}
	if it, err = e.systems.Item(ctx, draft); err != nil || it.Summary() != "needs_consent" || !it.SharedWithLive {
		t.Fatalf("draft: %+v %v", it, err)
	}
	if it, err = e.systems.Agree(ctx, by, draft, it.Digest, map[string]accesses.Choice{"get_issue": {}, "assign_issue": {Mode: "auto"}}); err != nil || it.Summary() != "ok" {
		t.Fatalf("agree for the draft: %+v %v", it, err)
	}
	c := e.live.Snapshot().SystemConnectionOf(access.DefaultAgent("sorter"), "", "tracker")
	if _, ok := c.Functions["assign_issue"]; ok || len(c.Functions) != 1 {
		t.Fatalf("the draft changed the agent that works: %+v", c.Functions)
	}
	if err := (&registry.Store{Pool: e.pool}).Transfer(ctx, "sorter", e.bob, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.read("sorter", e.bob); err == nil || !strings.Contains(err.Error(), "taken back") {
		t.Fatalf("the new owner reads with the key of the former one: %v", err)
	}
}

// A person removed from the organization takes the keys of their agents and drafts away: the next call is refused, the
// value is gone, and the one who gets the agent begins with a clean connection.
func TestAgentSystemOwnerLeaves(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	live := accesses.SystemTarget{Agent: "sorter", Owner: e.alice, System: "tracker", Functions: []string{"get_issue"}}
	draft := accesses.SystemTarget{Object: uuid.New(), Owner: e.alice, System: "tracker", Functions: []string{"get_issue"}}
	other := accesses.SystemTarget{Agent: "helper", Owner: e.bob, System: "tracker", Functions: []string{"get_issue"}}
	for _, c := range []struct {
		t   accesses.SystemTarget
		key string
	}{{live, annaKey}, {draft, annaKey}, {other, borisKey}} {
		it, err := e.systems.Enter(ctx, by, c.t.Owner, c.t, "", map[string]string{"key": c.key})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.systems.Agree(ctx, by, c.t, it.Digest, map[string]accesses.Choice{"get_issue": {}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member'), ($1, $3, 'member') ON CONFLICT DO NOTHING`,
		tenant.DefaultOrg, e.alice, e.bob); err != nil {
		t.Fatal(err)
	}
	if _, err := e.read("sorter", e.alice); err != nil {
		t.Fatalf("before: %v", err)
	}
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/organization/members/"+e.alice.String(), "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, raw)
	}
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "taken back") {
		t.Errorf("the agent goes on with the key of who left: %v", err)
	}
	if _, err := e.read("helper", e.bob); err != nil {
		t.Errorf("the agent of another owner stopped: %v", err)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values WHERE name LIKE 'key-%'`); n != "1" {
		t.Errorf("%s values left, want that of bob", n)
	}
	if n := e.one(t, `SELECT count(*)::text FROM system_connections WHERE object_id IS NOT NULL`); n != "0" {
		t.Errorf("%s connections of drafts left", n)
	}
	if d := e.one(t, `SELECT details::text FROM audit_log WHERE action = 'organization.member' AND details ? 'keys_erased'`); !strings.Contains(d, "sorter/tracker") || !strings.Contains(d, "draft ") {
		t.Errorf("the audit: %s", d)
	}
	if it, err := e.systems.Item(ctx, live); err != nil || it.State != "revoked" || !it.OwnerLeft {
		t.Errorf("what the administrator sees: %+v %v", it, err)
	}
	if err := (&registry.Store{Pool: e.pool}).Transfer(ctx, "sorter", e.bob, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	// the key they were entering at that moment is not kept
	late := draft
	late.Object = uuid.New()
	if _, err := e.systems.Enter(ctx, by, e.alice, late, "", map[string]string{"key": annaKey}); err == nil || !strings.Contains(err.Error(), "not in this organization") {
		t.Errorf("a key of who left is kept: %v", err)
	}
	live.Owner = e.bob
	if it, err := e.systems.Item(ctx, live); err != nil || it.State != "revoked" || it.OwnerLeft {
		t.Errorf("after the transfer: %+v %v", it, err)
	}
}

// A server nobody checked for mixing keys takes the key of one owner of the installation.
func TestAgentSystemOneOwner(t *testing.T) {
	e := newSystemEnv(t, "")
	if code, v, _ := e.do(t, "PUT", "sorter/systems/tracker", "alice", key(annaKey)); code != 200 {
		t.Fatalf("the first: %d %+v", code, v)
	}
	if code, v, _ := e.do(t, "PUT", "helper/systems/tracker", "bob", key(borisKey)); code != http.StatusConflict || v.Code != "one_owner" || strings.Contains(v.Error, "alice") {
		t.Fatalf("the second: %d %+v", code, v)
	}
	// it is said before the key is typed, and not to who has the key
	taken := func(who, agent string, want bool) {
		t.Helper()
		_, _, one := e.do(t, "GET", agent+"/systems/tracker", who, nil)
		_, all := rawCall(t, e.env, "GET", "/v1/systems", who, nil)
		if strings.Contains(one, `"taken":true`) != want || strings.Contains(all, `"taken":true`) != want {
			t.Errorf("taken for %s is not %v: %s %s", who, want, one, all)
		}
	}
	taken("bob", "helper", true)
	taken("alice", "sorter", false)
	if code, _, _ := e.do(t, "DELETE", "sorter/systems/tracker", "alice", nil); code != http.StatusNoContent {
		t.Fatal("revoke")
	}
	if code, v, _ := e.do(t, "PUT", "helper/systems/tracker", "bob", key(borisKey)); code != http.StatusConflict || v.Code != "one_owner" {
		t.Fatalf("a kept key of somebody else: %d %+v", code, v)
	}
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/me/keys/"+e.one(t, `SELECT id::text FROM system_keys`), "alice", nil); code != http.StatusNoContent {
		t.Fatalf("delete the key: %d %s", code, raw)
	}
	if code, v, _ := e.do(t, "PUT", "helper/systems/tracker", "bob", key(borisKey)); code != 200 {
		t.Fatalf("after the first went: %d %+v", code, v)
	}
}

// The connection of a draft is of the draft: it takes no name from anybody and touches no agent of the same name.
// A key is taken back whatever the package says, and an agent given away meanwhile gets no key of its former owner.
func TestAgentSystemLifecycle(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	alice, bob := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}, audit.Actor{Name: "bob", Account: e.bob, Kind: audit.KindPerson}
	fns := []string{"get_issue"}
	sorter := accesses.SystemTarget{Agent: "sorter", Owner: e.alice, System: "tracker", Functions: fns}
	// drafts that would be called as agents of others and of their own
	taken := accesses.SystemTarget{Agent: "helper", Object: uuid.New(), Owner: e.alice, System: "tracker", Functions: fns}
	same := accesses.SystemTarget{Agent: "sorter", Object: uuid.New(), Owner: e.alice, System: "tracker", Functions: fns}
	for name, tg := range map[string]accesses.SystemTarget{"sorter": sorter, "taken": taken, "same": same} {
		if _, err := e.systems.Enter(ctx, alice, e.alice, tg, "", map[string]string{"key": annaKey}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	helper := accesses.SystemTarget{Agent: "helper", Owner: e.bob, System: "tracker", Functions: fns}
	if it, err := e.systems.Enter(ctx, bob, e.bob, helper, "", map[string]string{"key": borisKey}); err != nil || it.ActsAs != "boris" {
		t.Fatalf("a draft of another stands in the way of the owner: %+v %v", it, err)
	}
	if err := e.systems.Revoke(ctx, alice, same); err != nil {
		t.Fatal(err)
	}
	if it, err := e.systems.Item(ctx, sorter); err != nil || it.State != "ok" {
		t.Fatalf("a draft of the same name took the connection of the agent: %+v %v", it, err)
	}
	// a trial of a draft goes by the connection of the draft
	if _, err := e.systems.Item(ctx, taken); err != nil {
		t.Fatal(err)
	}
	it, _ := e.systems.Item(ctx, taken)
	if _, err := e.systems.Agree(ctx, alice, taken, it.Digest, map[string]accesses.Choice{"get_issue": {}}); err != nil {
		t.Fatal(err)
	}
	sc := driver.ToolScope{Agent: "helper", TrialOwner: e.alice.String(), TrialObject: taken.Object.String(), Via: driver.ViaEval, Declared: []string{"tracker.get_issue"}}
	if out, err := e.guard.Call(ctx, sc, "tracker.get_issue", json.RawMessage(`{}`)); err != nil || !strings.Contains(string(out), "seen by anna") {
		t.Fatalf("a trial: %s %v", out, err)
	}
	// the latest version asks for nothing there: the key is still seen and taken back
	p, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 1, ModelClass: "c"}}})
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "2.0.0", "sha", p); err != nil {
		t.Fatal(err)
	}
	if code, raw := rawCall(t, e.env, "GET", "/v1/agents/sorter/systems", "alice", nil); code != 200 || !strings.Contains(raw, `"unused":true`) {
		t.Fatalf("a key the version does not name is not shown: %d %s", code, raw)
	}
	if code, _, _ := e.do(t, "DELETE", "sorter/systems/tracker", "alice", nil); code != http.StatusNoContent {
		t.Fatalf("it is not taken back: %d", code)
	}
	// the agent changes hands while the key is proved
	dial := e.systems.Dial
	e.systems.Dial = func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
		if err := (&registry.Store{Pool: e.pool}).Transfer(ctx, "sorter", e.bob, audit.Actor{Name: "ops"}); err != nil {
			t.Error(err)
		}
		return dial(y, "", h)
	}
	if _, err := e.systems.Enter(ctx, alice, e.alice, sorter, "", map[string]string{"key": annaKey}); err == nil {
		t.Fatal("the former owner entered a key for an agent of another")
	}
	e.systems.Dial = dial
	sorter.Owner = e.bob
	if it, err := e.systems.Enter(ctx, bob, e.bob, sorter, "", map[string]string{"key": borisKey}); err != nil || it.ActsAs != "boris" {
		t.Fatalf("the new owner: %+v %v", it, err)
	}
}
