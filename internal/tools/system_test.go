package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// connections is the store of connections of a test.
type connections struct {
	mu      sync.Mutex
	owner   uuid.UUID
	defs    map[string]driver.ToolDef
	seen    map[string]string
	refused []string
}

func (c *connections) Schemas(context.Context, string, string) (map[string]driver.ToolDef, error) {
	return c.defs, nil
}
func (c *connections) OwnerOf(context.Context, string) (uuid.UUID, error) { return c.owner, nil }
func (c *connections) Seen(_ context.Context, _ string, _ int, d map[string]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = d
	return nil
}
func (c *connections) Shown(context.Context, *integration.System, []driver.ToolDef) error { return nil }

func (c *connections) Token(context.Context, string, int64) (tools.Token, error) {
	return tools.Token{}, errors.New("no sign-ins here")
}

func (c *connections) Refused(_ context.Context, id string, rev int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused = append(c.refused, fmt.Sprint(id, "/", rev))
	return nil
}

type rate struct {
	mu   sync.Mutex
	left int
}

func (r *rate) TakeAll(uuid.UUID, ...budget.Limit) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.left--; r.left < 0 {
		return 0
	}
	return -1
}

func issueSchema(def string, typ string) map[string]any {
	return map[string]any{"type": "object", "description": "words " + def, "required": []any{"key"},
		"properties": map[string]any{"key": map[string]any{"type": typ, "description": "the key"}, "fields": map[string]any{"type": "string", "default": def}}}
}

// stand is a system with a server behind it, a connection of alice's agent and a guard over both.
type stand struct {
	srv   *testmcp.Server
	snap  *integration.Snapshot
	conn  *integration.SystemConnection
	store *connections
	guard *tools.Guard
	scope driver.ToolScope
	now   time.Time
	rate  *rate
}

func newStand(t *testing.T) *stand {
	t.Helper()
	st := &stand{now: time.Now(), rate: &rate{left: 100}}
	st.srv = testmcp.Start(t, testmcp.Config{Read: []string{"get_issue", "list_projects"}, Mutating: []string{"assign_issue"}, Header: "X-Tracker-Token",
		Keys: map[string]string{"anna": "key-anna-0123", "boris": "key-boris-0123"}, Schemas: map[string]map[string]any{"get_issue": issueSchema("a,b", "string")},
		Answers: map[string]string{"get_issue": `{"summary":"seen by {key}"}`}})
	sys := &integration.System{Name: "tracker", Title: "Tracker", URL: st.srv.URL, Origin: st.srv.URL, CallTimeout: 5 * time.Second, ListTTL: time.Minute,
		MaxResultBytes: 64 << 10, AnyOrg: true, IsolatedKeys: true,
		Auth: integration.SystemAuth{Fields: []integration.SystemField{{Name: "key", Secret: true}}, Headers: []integration.SystemHeader{{Name: "X-Tracker-Token", Value: "{key}"}}},
		Functions: map[string]integration.SystemFunction{"get_issue": {Title: "Read", Effect: "read"}, "list_projects": {Title: "List", Effect: "read"},
			"assign_issue": {Title: "Assign", Effect: "change", Expect: "$.key"}, "delete_issue": {Title: "Delete", Effect: "change", Closed: true, Reason: "people delete issues"}}}
	alice := uuid.New()
	st.conn = &integration.SystemConnection{ID: uuid.NewString(), Agent: "sorter", System: "tracker", Owner: alice.String(), KeyRev: 1, State: "ok",
		Fields: map[string]string{"key": "key-anna-0123"}, Functions: map[string]integration.Agreed{}}
	st.store = &connections{owner: alice, defs: map[string]driver.ToolDef{"get_issue": {Name: "get_issue", Description: "agreed words", InputSchema: json.RawMessage(`{"type":"object"}`)}}}
	sc, _ := json.Marshal(issueSchema("a,b", "string"))
	st.conn.Functions["get_issue"] = integration.Agreed{Digest: integration.FunctionDigest("get_issue", "read", sc), Effect: "read"}
	st.conn.Functions["assign_issue"] = integration.Agreed{Digest: "x", Effect: "change", Mode: "auto"}
	// the test keeps the key among the plain fields: how it is stored is checked with the store
	sys.Auth.Fields[0].Secret = false
	st.snap = integration.NewSnapshot(integration.Snapshot{Systems: map[string]*integration.System{"tracker": sys},
		SystemOrgs:        map[uuid.UUID]string{access.DefaultOrg: "default"},
		SystemConnections: map[string]*integration.SystemConnection{"sorter\x1ftracker": st.conn}})
	masker := secret.NewSet(nil)
	st.guard = tools.New(tools.Config{Live: integration.StaticLive(st.snap), Masker: masker, Connections: st.store, Budget: st.rate, Now: func() time.Time { return st.now },
		Systems: func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
			return mcp.NewBackend(mcp.BackendConfig{URL: y.URL, Headers: h, Origin: y.Origin})
		}})
	st.scope = driver.ToolScope{RunID: "r1", Agent: "sorter", Scenario: "sort", Via: driver.ViaLoop, Owner: alice,
		Declared: []string{"tracker.get_issue", "tracker.assign_issue", "tracker.delete_issue", "tracker.list_projects"}}
	return st
}

func (st *stand) call(fn string) (string, error) {
	out, err := st.guard.Call(tenant.Background(), st.scope, "tracker."+fn, json.RawMessage(`{"key":"OPS-1"}`))
	return string(out), err
}

// The model gets the functions the owner agreed to, by the words they agreed to, and a reason for each other;
// a read goes with the key of the connection.
func TestSystemRead(t *testing.T) {
	st := newStand(t)
	l, err := st.guard.List(tenant.Background(), st.scope)
	if err != nil || len(l.Defs) != 1 || l.Defs[0].Name != "tracker.get_issue" || l.Defs[0].Description != "agreed words" {
		t.Fatalf("list: %+v %v", l, err)
	}
	why := map[string]string{}
	for _, n := range l.Unavailable {
		why[n.Tool] = n.Reason
	}
	for tool, want := range map[string]string{"tracker.assign_issue": "changes the system", "tracker.delete_issue": "people delete issues", "tracker.list_projects": "has not agreed"} {
		if !strings.Contains(why[tool], want) {
			t.Errorf("%s: %q, want %q", tool, why[tool], want)
		}
	}
	if st.srv.Requests() != 0 {
		t.Errorf("the list of a step asked the server %d times", st.srv.Requests())
	}
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "seen by anna") {
		t.Fatalf("read: %s %v", out, err)
	}
	for _, fn := range []string{"assign_issue", "delete_issue", "list_projects"} {
		var te *driver.ToolError
		if _, err := st.call(fn); !errors.As(err, &te) {
			t.Errorf("%s in the loop: %v", fn, err)
		}
		st.scope.Via = driver.ViaAction
		if _, err := st.call(fn); !errors.Is(err, driver.ErrDenied) {
			t.Errorf("%s as an action: %v", fn, err)
		}
		st.scope.Via = driver.ViaLoop
	}
	if n := st.srv.Count("assign_issue") + st.srv.Count("delete_issue") + st.srv.Count("list_projects"); n != 0 {
		t.Fatalf("%d refused calls reached the server", n)
	}
}

// What takes a connection away stops the next call: revoked, of another owner, refused, closed by the
// installation. The key of one never answers for another.
func TestSystemRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*stand)
		want   string
	}{
		"revoked":        {func(s *stand) { s.conn.State = "revoked" }, "taken back"},
		"refused":        {func(s *stand) { s.conn.State = "refused" }, "refuses the key"},
		"another owner":  {func(s *stand) { s.conn.Owner = uuid.NewString() }, "another owner"},
		"closed":         {func(s *stand) { s.snap.Systems["tracker"].AnyOrg = false }, "does not open"},
		"never made":     {func(s *stand) { delete(s.snap.SystemConnections, "sorter\x1ftracker") }, "nobody connected"},
		"no agreement":   {func(s *stand) { delete(s.conn.Functions, "get_issue") }, "has not agreed"},
		"hour is full":   {func(s *stand) { s.rate.left = 0 }, "too many calls"},
		"changed before": {func(s *stand) { s.conn.Seen = map[string]string{"get_issue": "other"} }, "agreed to any more"},
	} {
		st := newStand(t)
		tc.change(st)
		_, err := st.call("get_issue")
		var te *driver.ToolError
		if !errors.As(err, &te) || !strings.Contains(te.Text, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if n := st.srv.Count("get_issue"); n != 0 {
			t.Errorf("%s: the server was called %d times", name, n)
		}
	}
}

// A server that writes its words and defaults anew goes on; one whose arguments changed stops that function
// after list_ttl, and the store learns what the server shows.
func TestSystemFunctionChanged(t *testing.T) {
	st := newStand(t)
	if _, err := st.call("get_issue"); err != nil {
		t.Fatal(err)
	}
	later := func() { st.now = st.now.Add(2 * time.Minute) }
	st.srv.SetSchema("get_issue", issueSchema("b,a", "string"))
	later()
	if _, err := st.call("get_issue"); err != nil {
		t.Fatalf("other words and defaults: %v", err)
	}
	st.srv.SetSchema("get_issue", issueSchema("b,a", "integer"))
	later()
	n := st.srv.Count("get_issue")
	if _, err := st.call("get_issue"); err == nil || !strings.Contains(err.Error(), "agreed to any more") {
		t.Fatalf("another argument: %v", err)
	}
	if st.srv.Count("get_issue") != n {
		t.Fatal("a changed function was called")
	}
	if st.store.seen["get_issue"] == "" || st.store.seen["get_issue"] == st.conn.Functions["get_issue"].Digest {
		t.Fatalf("seen: %v", st.store.seen)
	}
}

// A new key is a new session; a key the server refuses marks its revision.
func TestSystemKeys(t *testing.T) {
	st := newStand(t)
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "anna") {
		t.Fatalf("%s %v", out, err)
	}
	st.conn.Fields, st.conn.KeyRev = map[string]string{"key": "key-boris-0123"}, 2
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "boris") {
		t.Fatalf("after a new key: %s %v", out, err)
	}
	st.srv.SetKeys(map[string]string{"anna": "key-anna-0123"})
	st.now = st.now.Add(2 * time.Minute)
	if _, err := st.call("get_issue"); err == nil || !strings.Contains(err.Error(), "refuses the key") || strings.Contains(err.Error(), "key-boris") {
		t.Fatalf("a refused key: %v", err)
	}
	if want := st.conn.ID + "/2"; len(st.store.refused) != 1 || st.store.refused[0] != want {
		t.Fatalf("marked: %v", st.store.refused)
	}
}

// 403 is a right the key does not have: the read fails, a change is refused for good and does not repeat, and the key
// goes on working for the other agents with it.
func TestSystemForbidden(t *testing.T) {
	st := newStand(t)
	st.srv.SetMode("403")
	if _, err := st.call("get_issue"); err == nil || !strings.Contains(err.Error(), "no right") {
		t.Errorf("a read: %v", err)
	}
	sc := st.scope
	st.store.defs["assign_issue"] = driver.ToolDef{Name: "assign_issue", InputSchema: json.RawMessage(`{"type":"object"}`)}
	sc.Via, sc.BeforeSend = driver.ViaAction, func(context.Context, json.RawMessage) error { return nil }
	if _, err := st.guard.Call(driver.AtMostOnce(tenant.Background()), sc, "tracker.assign_issue", json.RawMessage(`{"key":"OPS-1"}`)); !errors.Is(err, driver.ErrRefused) || errors.Is(err, driver.ErrNotSent) {
		t.Errorf("a change: %v", err)
	}
	if len(st.store.refused) != 0 {
		t.Errorf("the key is marked: %v", st.store.refused)
	}
	st.srv.SetMode("ok")
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "anna") {
		t.Errorf("after it: %s %v", out, err)
	}
}

// Two owners at one server at once: every answer is of the key of the caller.
func TestSystemTwoOwners(t *testing.T) {
	st := newStand(t)
	other := *st.conn
	other.ID, other.Agent, other.Fields = uuid.NewString(), "helper", map[string]string{"key": "key-boris-0123"}
	st.snap.SystemConnections["helper\x1ftracker"] = &other
	var wg sync.WaitGroup
	wrong := make(chan string, 200)
	for i := range 100 {
		sc, want := st.scope, "anna"
		if i%2 == 1 {
			sc.Agent, want = "helper", "boris"
		}
		sc.RunID = fmt.Sprint("r", i)
		wg.Go(func() {
			out, err := st.guard.Call(tenant.Background(), sc, "tracker.get_issue", json.RawMessage(`{"key":"OPS-1"}`))
			if err != nil || !strings.Contains(string(out), "seen by "+want) {
				wrong <- fmt.Sprint(want, ": ", string(out), err)
			}
		})
	}
	wg.Wait()
	close(wrong)
	for w := range wrong {
		t.Error(w)
	}
}

// An agent the platform let in through a server of the file goes on by it until its owner connects the system;
// from then on the connection decides, and one taken back is not replaced by the access of the file.
func TestSystemBesideFile(t *testing.T) {
	st := newStand(t)
	file := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Gateway: true, Refs: []string{"tracker"}, Answers: map[string]string{"get_issue": "by the file"}})
	conns := st.snap.SystemConnections
	build := func(agents ...string) {
		st.snap = integration.NewSnapshot(integration.Snapshot{Systems: st.snap.Systems, SystemOrgs: st.snap.SystemOrgs, SystemConnections: conns, Refs: []string{"tracker"},
			Servers: map[string]*integration.Server{"gateway": {Name: "gateway", URL: file.URL, Origin: file.URL, Gateway: true, Separator: "-", Auth: integration.Auth{Type: "none"},
				Read: map[string][]string{"tracker": {"get_issue"}}, Agents: agents, CallTimeout: 5 * time.Second, MaxResultBytes: 64 << 10, ListTTL: time.Minute}}})
		sys := st.snap
		st.guard = tools.New(tools.Config{Live: integration.StaticLive(sys), Masker: secret.NewSet(nil), Connections: st.store, Budget: st.rate,
			Systems: func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
				return mcp.NewBackend(mcp.BackendConfig{URL: y.URL, Headers: h, Origin: y.Origin})
			},
			Backends: func(srv *integration.Server, h integration.HeaderFunc) (tools.Backend, error) {
				return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
			}})
	}
	conns = map[string]*integration.SystemConnection{}
	build("sorter")
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "by the file") {
		t.Fatalf("before a connection: %s %v", out, err)
	}
	// a gateway that does not let the agent in is not in the way of the card
	build("someone-else")
	if _, err := st.call("get_issue"); err == nil || !strings.Contains(err.Error(), "nobody connected") {
		t.Fatalf("behind a gateway of others: %v", err)
	}
	conns = map[string]*integration.SystemConnection{"sorter\x1ftracker": st.conn}
	build("sorter")
	if out, err := st.call("get_issue"); err != nil || !strings.Contains(out, "seen by anna") {
		t.Fatalf("with a connection: %s %v", out, err)
	}
	st.conn.State = integration.ConnectionRevoked
	n := file.Count("tracker-get_issue")
	if _, err := st.call("get_issue"); err == nil || !strings.Contains(err.Error(), "taken back") || file.Count("tracker-get_issue") != n {
		t.Fatalf("taken back, the file took its place: %v", err)
	}
}
