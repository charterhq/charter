package scripts_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/scripts"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

const accKey = "acc-key-canary-0123456789"

// crmSystem is a system read through an integration: it answers under /api and keeps what reached it.
func crmSystem(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.reqs = append(u.reqs, r)
		u.mu.Unlock()
		switch {
		case r.URL.Path == "/api/deals" || r.URL.Path == "/rest/7/"+accKey+"/api/deals":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/api/deals/next":
			http.Redirect(w, r, "/api/deals?page=2", http.StatusFound)
		case r.URL.Path == "/rest/7/"+accKey+"/api/deals/next":
			http.Redirect(w, r, "/rest/7/"+accKey+"/api/deals?page=2", http.StatusFound)
		case r.URL.Path == "/api/deals/leak":
			http.Redirect(w, r, "/api/deals?token="+accKey, http.StatusFound)
		case r.URL.Path == "/api/busy":
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

type accSetup struct {
	auth     string
	fields   map[string]string
	digest   string
	state    string
	owner    string // "" – the owner of the agent
	noAccess bool
	owners   *integration.Owners
	rate     int
	requests int  // requests of a call; 0 – 50
	public   bool // the listener of runners on all interfaces: a runner in a container reaches it
	// generated: pool other is owners.generated_pool
	generated bool
	// broken: the canaries of the integration failed past the limit
	broken bool
}

// accReplica is a replica whose registry has an access of agentA to integration crm at the system.
func accReplica(t *testing.T, u *upstream, s accSetup) (replica, driver.ScriptFunction) {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Background()
	owner := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO accounts (id, issuer, subject, username) VALUES ($1, 'https://id.example', $2, $2)`, owner, owner.String()); err != nil {
		t.Fatal(err)
	}
	testdb.Agent(t, pool, agentA, owner)
	values, err := secret.NewValues(pool, []byte(strings.Repeat("k", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask, Values: values})
	if err != nil {
		t.Fatal(err)
	}
	if s.auth == "" {
		s.auth = `{"type":"header","header":"Authorization","scheme":"Bearer"}`
	}
	fn := fn("deals", "python3")
	fn.Integration = "crm"
	fn.Access = &driver.ScriptIntegration{Name: "crm", Auth: json.RawMessage(s.auth), Prefixes: []string{"/api/deals"}, OpsDigest: "sha256:ops"}
	if s.digest == "" {
		s.digest = "sha256:ops"
	}
	if s.state == "" {
		s.state = "ok"
	}
	accOwner := owner.String()
	if s.owner != "" {
		accOwner = s.owner
	}
	id := uuid.NewString()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"key", "token"} {
		if err := values.Set(ctx, tx, integration.AccessSecretName(id, f), accKey, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	port := u.srv.URL[strings.LastIndex(u.srv.URL, ":")+1:]
	owners := integration.Owners{Enabled: true, AllowHTTP: true, PrivateNetworks: []string{"127.0.0.0/8"}, Ports: []int{atoi(port)}}
	if s.owners != nil {
		owners = *s.owners
	}
	pools := map[string]*integration.Pool{"qa": {Name: "qa", Agents: []string{agentA}}}
	if s.generated {
		owners.GeneratedPool = "other"
		pools["other"] = &integration.Pool{Name: "other", AnyAgent: true, Generated: true}
	}
	accesses := map[string]*integration.IntegrationAccess{}
	if !s.noAccess {
		a := &integration.IntegrationAccess{ID: id, Agent: agentA, Integration: "crm", Owner: accOwner, Origin: u.srv.URL,
			Auth: json.RawMessage(s.auth), Fields: s.fields, OpsDigest: s.digest, State: s.state, Broken: s.broken}
		accesses[agentA+"\x1f"+"crm"] = a
	}
	snap := integration.NewSnapshot(integration.Snapshot{
		Pools:               pools,
		IntegrationAccesses: accesses,
		Owners:              owners,
	})
	cfg := settings()
	cfg.ProxyRequests, cfg.ProxyResponse, cfg.ProxyTotal, cfg.ProxyTimeout = 50, 1024, 4096, 2*time.Second
	if s.requests > 0 {
		cfg.ProxyRequests, cfg.ProxyTotal = s.requests, int64(s.requests)*1024
	}
	svc := scripts.New(pool, cfg, func() *integration.Snapshot { return snap }, nil)
	svc.Keys, svc.Masker, svc.AccessRate = store, mask, s.rate
	mask.Add(accKey)
	cctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	svc.Start(cctx)
	srv := httptest.NewUnstartedServer(svc.Handler())
	if s.public {
		ln, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = srv.Listener.Close()
		srv.Listener = ln
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return replica{svc: svc, url: "ws" + strings.TrimPrefix(srv.URL, "http") + runnerproto.Path}, fn
}

func accCall(t *testing.T, r replica, f driver.ScriptFunction, reqs []runnerproto.Frame) map[int64]answer {
	t.Helper()
	runNet(t, r.url, reqs)
	waitRunner(t, r.svc, 1)
	out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "" {
		t.Fatalf("call: %+v %v", out, err)
	}
	got := map[int64]answer{}
	if err := json.Unmarshal(out.Output, &got); err != nil {
		t.Fatalf("output %s: %v", out.Output, err)
	}
	for _, a := range got {
		if strings.Contains(a.Body, accKey) || strings.Contains(a.Cut, accKey) {
			t.Fatalf("the key reached the script: %+v", a)
		}
		for _, h := range a.Headers {
			if strings.Contains(h[1], accKey) {
				t.Fatalf("the key in a header to the script: %v", h)
			}
		}
	}
	return got
}

// A request through an integration goes to the origin of the access with the key of the owner, only under
// the prefixes of the operations; the script never sees the key, a redirect comes back as an address of
// the integration.
// A function of an integration goes only to the pool of generated code; an ordinary function of the same
// agent never goes there.
func TestGeneratedPool(t *testing.T) {
	r, f := accReplica(t, crmSystem(t), accSetup{generated: true})
	qa := runFake(t, r.url, tokQA, []string{"python3"}, echo)
	gen := runFake(t, r.url, tokOther, []string{"python3"}, echo)
	waitRunner(t, r.svc, 2)
	sc := driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}
	for _, c := range []struct {
		f      driver.ScriptFunction
		runner *fakeRunner
	}{{f, gen}, {fn("plain", "python3"), qa}, {f, gen}} {
		c.runner.mu.Lock()
		before := len(c.runner.starts)
		c.runner.mu.Unlock()
		if out, err := r.svc.Call(tenant.Background(), sc, c.f, json.RawMessage(`{}`), nil); err != nil || out.Failure != "" {
			t.Fatalf("%s: %+v %v", c.f.Name, out, err)
		}
		c.runner.mu.Lock()
		after := len(c.runner.starts)
		c.runner.mu.Unlock()
		if after != before+1 {
			t.Fatalf("%s ran on the wrong pool", c.f.Name)
		}
	}
	qa.mu.Lock()
	defer qa.mu.Unlock()
	gen.mu.Lock()
	defer gen.mu.Unlock()
	if len(qa.starts) != 1 || len(gen.starts) != 2 {
		t.Fatalf("qa took %d, generated took %d", len(qa.starts), len(gen.starts))
	}
}

// A trial calls a function of a draft as code a model wrote: the access counts when the creator of the
// object entered it, whether the agent is published or not; only the pool of generated code runs it; the
// statuses the system answered come back.
func TestServiceTrial(t *testing.T) {
	creator := uuid.New()
	r, f := accReplica(t, crmSystem(t), accSetup{generated: true, owner: creator.String()})
	runNetAs(t, r.url, tokOther, []runnerproto.Frame{{ID: 1, Endpoint: "crm", Target: "/api/deals"}, {ID: 2, Endpoint: "crm", Target: "/api/nothing"}})
	waitRunner(t, r.svc, 1)
	if out, err := r.svc.Trial(tenant.Background(), uuid.New(), agentA, f, json.RawMessage(`{}`)); err != nil || out.Failure != "integration_unavailable" {
		t.Fatalf("someone else's trial: %+v %v", out, err)
	}
	out, err := r.svc.Trial(tenant.Background(), creator, agentA, f, json.RawMessage(`{}`))
	if err != nil || out.Failure != "" {
		t.Fatalf("trial: %+v %v", out, err)
	}
	var statuses []int
	for _, e := range out.Events {
		if s, ok := e.Data["statuses"].([]int); ok && e.Kind == tools.EventScriptNet {
			statuses = append(statuses, s...)
		}
	}
	if len(statuses) != 1 || statuses[0] != 200 {
		t.Fatalf("statuses %v in %+v", statuses, out.Events)
	}
}

// A canary calls a broken integration: a passing one is how it stops being broken. The functions of the
// agent are refused meanwhile.
func TestServiceCanary(t *testing.T) {
	r, f := accReplica(t, crmSystem(t), accSetup{broken: true})
	runNetAs(t, r.url, tokQA, []runnerproto.Frame{{ID: 1, Endpoint: "crm", Target: "/api/deals"}})
	waitRunner(t, r.svc, 1)
	out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "integration_unavailable" || !strings.Contains(out.Text, "broken") {
		t.Fatalf("a function of a broken integration: %+v %v", out, err)
	}
	out, err = r.svc.Canary(tenant.Background(), agentA, "1.0.0", f, json.RawMessage(`{}`))
	if err != nil || out.Failure != "" {
		t.Fatalf("canary: %+v %v", out, err)
	}
}

func TestIntegrationProxy(t *testing.T) {
	u := crmSystem(t)
	r, f := accReplica(t, u, accSetup{})
	got := accCall(t, r, f, []runnerproto.Frame{
		{ID: 1, Endpoint: "crm", Target: "/api/deals?limit=3"},
		{ID: 2, Endpoint: "crm", Target: "/api/other"},
		{ID: 3, Endpoint: "crm", Target: "/api/dealsx"},
		{ID: 4, Endpoint: "crm", Target: "/api/deals", Method: "POST"},
		{ID: 5, Endpoint: "crm", Target: "/api/deals?k=" + accKey},
		{ID: 6, Endpoint: "crm", Target: "/api/deals/next"},
		{ID: 7, Endpoint: "sys", Target: "/api/deals"},
	})
	if got[1].Status != 200 || got[1].Body != `{"items":[]}` {
		t.Fatalf("read: %+v", got[1])
	}
	for id, want := range map[int64]string{2: scripts.DenyOperation, 3: scripts.DenyOperation, 4: scripts.DenyMethod, 5: scripts.DenySecretInURL, 7: scripts.DenyEndpoint} {
		if got[id].Error != want {
			t.Errorf("request %d: %+v, want %s", id, got[id], want)
		}
	}
	if got[6].Status != http.StatusFound || !hasHeader(got[6].Headers, "Location", "/crm/api/deals?page=2") {
		t.Errorf("redirect: %+v", got[6])
	}
	reached := u.seen()
	if len(reached) != 2 {
		t.Fatalf("%d requests reached the system, want 2", len(reached))
	}
	for _, req := range reached {
		if req.Header.Get("Authorization") != "Bearer "+accKey || req.URL.Query().Get("k") != "" {
			t.Fatalf("request at the system: %v %v", req.URL, req.Header)
		}
	}
}

// What a script asks costs the core a bounded amount: refusals past the first ones are counted, names
// the function did not declare go nowhere, a Range never reaches the system, a redirect that carries the
// key under another name stays with the system.
func TestIntegrationBounds(t *testing.T) {
	u := crmSystem(t)
	r, f := accReplica(t, u, accSetup{})
	reqs := []runnerproto.Frame{
		{ID: 1, Endpoint: "crm", Target: "/api/deals", Headers: [][2]string{{"Range", "bytes=0-3"}}},
		{ID: 2, Endpoint: "crm", Target: "/api/deals/leak"},
	}
	for i := 0; i < 300; i++ {
		reqs = append(reqs, runnerproto.Frame{ID: int64(10 + i), Endpoint: strings.Repeat("x", 500) + strconv.Itoa(i), Target: "/x"})
	}
	runNet(t, r.url, reqs)
	waitRunner(t, r.svc, 1)
	out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "" {
		t.Fatalf("call: %+v %v", out, err)
	}
	var got map[int64]answer
	_ = json.Unmarshal(out.Output, &got)
	for _, req := range u.seen() {
		if req.Header.Get("Range") != "" {
			t.Fatalf("Range reached the system: %v", req.Header)
		}
	}
	denied, more := 0, 0
	for _, e := range out.Events {
		if e.Kind != tools.EventScriptDenied {
			continue
		}
		if e.Data["reason"] == "more" {
			more, _ = e.Data["count"].(int)
			continue
		}
		denied++
		if ep, _ := e.Data["endpoint"].(string); ep != "?" && ep != "crm" {
			t.Fatalf("a name the script chose went to the journal: %q", ep)
		}
	}
	// 300 names nobody declared and the redirect with the key
	if denied != 32 || denied+more != 301 || got[2].Error != scripts.DenyRedirect {
		t.Fatalf("refusals: %d kept, %d more", denied, more)
	}
	if b, _ := json.Marshal(out.Events); len(b) > 16<<10 {
		t.Fatalf("events of the call: %d bytes", len(b))
	}
}

// The other ways in: a template of two fields, basic, the query and the base of the path.
func TestIntegrationWaysIn(t *testing.T) {
	for _, tc := range []struct {
		name, auth string
		fields     map[string]string
		check      func(*http.Request) bool
		target     string
	}{
		{"template", `{"type":"header","header":"Authorization","template":"OAuth k=\"{key}\", t=\"{token}\"","fields":[{"name":"key"},{"name":"token"}]}`, nil,
			func(r *http.Request) bool {
				return r.Header.Get("Authorization") == `OAuth k="`+accKey+`", t="`+accKey+`"`
			}, "/api/deals"},
		{"basic", `{"type":"basic","username":"reader"}`, nil,
			func(r *http.Request) bool {
				return r.Header.Get("Authorization") == "Basic "+base64.StdEncoding.EncodeToString([]byte("reader:"+accKey))
			}, "/api/deals"},
		{"query", `{"type":"query","param":"key"}`, nil,
			func(r *http.Request) bool {
				return r.URL.Query().Get("key") == accKey && r.URL.Query().Get("limit") == "3"
			}, "/api/deals?limit=3"},
		{"path", `{"type":"path","base":"/rest/{user}/{key}","fields":[{"name":"user","secret":false},{"name":"key"}]}`, map[string]string{"user": "7"},
			func(r *http.Request) bool { return r.URL.Path == "/rest/7/"+accKey+"/api/deals" }, "/api/deals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := crmSystem(t)
			r, f := accReplica(t, u, accSetup{auth: tc.auth, fields: tc.fields})
			got := accCall(t, r, f, []runnerproto.Frame{{ID: 1, Endpoint: "crm", Target: tc.target}, {ID: 2, Endpoint: "crm", Target: "/api/deals/next"}})
			if got[1].Status != 200 {
				t.Fatalf("read: %+v", got[1])
			}
			reached := u.seen()
			if !slices.ContainsFunc(reached, tc.check) {
				t.Fatalf("no request at the system carries the access: %d requests", len(reached))
			}
			if tc.name == "path" && !hasHeader(got[2].Headers, "Location", "/crm/api/deals?page=2") {
				t.Fatalf("a redirect under the base: %+v", got[2])
			}
		})
	}
}

// A call is not even queued without a live access of the owner agreed to the operations of the version.
func TestIntegrationAccessRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    accSetup
	}{
		{"no access", accSetup{noAccess: true}},
		{"refused key", accSetup{state: "refused"}},
		{"not agreed", accSetup{digest: "sha256:other"}},
		{"another way in", accSetup{auth: `{"type":"query","param":"key"}`}},
		{"another owner", accSetup{owner: uuid.NewString()}},
		{"broken", accSetup{broken: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := crmSystem(t)
			r, f := accReplica(t, u, tc.s)
			if tc.name == "another way in" {
				f.Access.Auth = json.RawMessage(`{"type":"header","header":"X-Key"}`)
			}
			out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(`{}`), nil)
			if err != nil || out.Failure != "integration_unavailable" || out.Text == "" {
				t.Fatalf("call: %+v %v", out, err)
			}
			if len(u.seen()) != 0 {
				t.Fatal("a request reached the system")
			}
		})
	}
}

// The policy of the installation: a system in a private network the installation did not allow is not
// reached; the budget of an access ends; a 429 with a short Retry-After is repeated once.
func TestIntegrationPolicy(t *testing.T) {
	u := crmSystem(t)
	r, f := accReplica(t, u, accSetup{owners: &integration.Owners{Enabled: true, AllowHTTP: true}})
	got := accCall(t, r, f, []runnerproto.Frame{{ID: 1, Endpoint: "crm", Target: "/api/deals"}})
	if got[1].Error != scripts.DenyPrivate || len(u.seen()) != 0 {
		t.Fatalf("private network: %+v, %d reached", got[1], len(u.seen()))
	}

	u = crmSystem(t)
	r, f = accReplica(t, u, accSetup{rate: 2})
	got = accCall(t, r, f, []runnerproto.Frame{
		{ID: 1, Endpoint: "crm", Target: "/api/deals"}, {ID: 2, Endpoint: "crm", Target: "/api/deals"}, {ID: 3, Endpoint: "crm", Target: "/api/deals"}})
	budget := 0
	for _, a := range got {
		if a.Error == scripts.DenyBudget {
			budget++
		}
	}
	if budget != 1 || len(u.seen()) != 2 {
		t.Fatalf("budget of 2: %+v, %d reached", got, len(u.seen()))
	}

	u = crmSystem(t)
	f.Access.Prefixes = []string{"/api/busy"}
	r, f2 := accReplica(t, u, accSetup{})
	f2.Access.Prefixes = []string{"/api/busy"}
	got = accCall(t, r, f2, []runnerproto.Frame{{ID: 1, Endpoint: "crm", Target: "/api/busy"}})
	if got[1].Status != http.StatusTooManyRequests || len(u.seen()) != 2 {
		t.Fatalf("429 repeated once: %+v, %d reached", got[1], len(u.seen()))
	}
}

func hasHeader(hs [][2]string, name, value string) bool {
	for _, h := range hs {
		if h[0] == name && h[1] == value {
			return true
		}
	}
	return false
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}
