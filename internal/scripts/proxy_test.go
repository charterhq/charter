package scripts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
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

const sysKey = "sys-key-canary-0123456789"

// answer is what the script got for one request: the status or the refusal, the body and a cut.
type answer struct {
	Status  int         `json:"status"`
	Error   string      `json:"error"`
	Headers [][2]string `json:"headers"`
	Body    string      `json:"body"`
	Cut     string      `json:"cut"`
}

// upstream is the system behind an endpoint: it keeps what reached it.
type upstream struct {
	mu   sync.Mutex
	reqs []*http.Request
	srv  *httptest.Server
}

func (u *upstream) seen() []*http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request{}, u.reqs...)
}

func startUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.reqs = append(u.reqs, r)
		u.mu.Unlock()
		switch r.URL.Path {
		case "/api/ok":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Secret-Header", "dropped")
			w.Header().Set("Set-Cookie", "s=1")
			_, _ = w.Write([]byte("hello " + r.URL.RawQuery))
		case "/api/big":
			w.Header().Set("Content-Length", "2000")
			_, _ = w.Write([]byte(strings.Repeat("x", 2000)))
		case "/api/stream":
			for range 4 {
				_, _ = w.Write([]byte(strings.Repeat("y", 600)))
				w.(http.Flusher).Flush()
			}
		case "/api/in":
			http.Redirect(w, r, "/api/ok?x=1", http.StatusFound)
		case "/api/out":
			http.Redirect(w, r, "https://evil.example.com/api/ok", http.StatusFound)
		case "/api/aside":
			http.Redirect(w, r, "/private/x", http.StatusFound)
		case "/api/slow":
			time.Sleep(time.Second)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// netReplica is a replica of the core whose registry has endpoint sys for agentA in pool qa.
func netReplica(t *testing.T, u *upstream) replica {
	t.Helper()
	pool := testdb.New(t)
	t.Setenv("CHARTER_SECRET_SYS", sysKey)
	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := integration.Origin(u.srv.URL)
	snap := integration.NewSnapshot(integration.Snapshot{
		Pools:   map[string]*integration.Pool{"qa": {Name: "qa", Agents: []string{agentA}}},
		Secrets: map[string]*integration.Secret{"sys-token": {Name: "sys-token", Ref: "env:CHARTER_SECRET_SYS", Origin: origin}},
		Endpoints: map[string]*integration.Endpoint{
			"sys":   {Name: "sys", Origin: origin, Prefixes: []string{"/api"}, Agents: []string{agentA}, Auth: integration.Auth{Type: "header", Scheme: "Bearer", Secret: "sys-token"}},
			"other": {Name: "other", Origin: origin, Prefixes: []string{"/"}, Agents: []string{agentA}, Auth: integration.Auth{Type: "header", Secret: "sys-token"}},
		},
	})
	cfg := settings()
	cfg.ProxyRequests, cfg.ProxyResponse, cfg.ProxyTotal, cfg.ProxyTimeout = 50, 1024, 4096, 300*time.Millisecond
	svc := scripts.New(pool, cfg, func() *integration.Snapshot { return snap }, nil)
	svc.Keys, svc.Masker = store, mask
	// the key is a secret of the installation: the masker knows it once it is read
	mask.Add(sysKey)
	ctx, cancel := context.WithCancel(tenant.Background())
	t.Cleanup(cancel)
	svc.Start(ctx)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	return replica{svc: svc, url: "ws" + strings.TrimPrefix(srv.URL, "http") + runnerproto.Path}
}

// runNet is a runner whose script sends the requests at once, reads every answer and prints them by id.
// after are frames it sends after exit.
func runNet(t *testing.T, url string, reqs []runnerproto.Frame, after ...runnerproto.Frame) {
	t.Helper()
	runNetAs(t, url, tokQA, reqs, after...)
}

// runNetAs is runNet with the token of a pool.
func runNetAs(t *testing.T, url, token string, reqs []runnerproto.Frame, after ...runnerproto.Frame) {
	t.Helper()
	ctx, cancel := context.WithCancel(tenant.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + token}}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(runnerproto.MaxStartFrame)
		write := func(f runnerproto.Frame) error {
			b, _ := runnerproto.Encode(f)
			return c.Write(ctx, websocket.MessageText, b)
		}
		_ = write(runnerproto.Frame{T: runnerproto.THello, Instance: uuid.NewString(), Runtimes: []string{"python3"}, Version: "test", Egress: "closed"})
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		for _, r := range reqs {
			r.T = runnerproto.THTTPReq
			if r.Method == "" {
				r.Method = "GET"
			}
			_ = write(r)
		}
		got := map[int64]*answer{}
		open := len(reqs)
		for open > 0 {
			_, b, err := c.Read(ctx)
			if err != nil {
				break
			}
			f, _ := runnerproto.Decode(b)
			a := got[f.ID]
			if a == nil {
				a = &answer{}
				got[f.ID] = a
			}
			switch f.T {
			case runnerproto.THTTPRes:
				a.Status, a.Error, a.Headers = f.Status, f.Error, f.Headers
				if f.Error != "" {
					open--
				}
			case runnerproto.THTTPBody:
				a.Body += string(f.Data)
				a.Cut = f.Error
				if f.End {
					open--
				}
			}
		}
		out, _ := json.Marshal(got)
		_ = write(runnerproto.Frame{T: runnerproto.TExit, Stdout: out, DurationMS: 1})
		for _, f := range after {
			_ = write(f)
		}
		_, _, _ = c.Read(ctx)
	}()
}

func netCall(t *testing.T, r replica, endpoints []string, reqs []runnerproto.Frame, after ...runnerproto.Frame) (map[int64]answer, tools.ScriptOutcome) {
	t.Helper()
	runNet(t, r.url, reqs, after...)
	waitRunner(t, r.svc, 1)
	f := fn("trace", "python3")
	f.Endpoints = endpoints
	out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "" {
		t.Fatalf("call: %+v %v", out, err)
	}
	got := map[int64]answer{}
	if err := json.Unmarshal(out.Output, &got); err != nil {
		t.Fatalf("output %s: %v", out.Output, err)
	}
	return got, out
}

func events(out tools.ScriptOutcome, kind string) []map[string]any {
	var res []map[string]any
	for _, e := range out.Events {
		if e.Kind == kind {
			res = append(res, e.Data)
		}
	}
	return res
}

// The proxy of endpoints: a request under the prefixes gets the key of the installation and the answer
// with the headers of the white list; every forbidden form of a request is refused with its code and
// reaches nothing; redirects of the same origin under the prefixes come back as addresses of the
// endpoint, others are refused; the sizes and times of answers are bounded.
func TestProxy(t *testing.T) {
	u := startUpstream(t)
	r := netReplica(t, u)
	type tc struct {
		target, method string
		headers        [][2]string
		endpoint       string
		want           string // the code of the refusal, or "" for an answer
	}
	cases := []tc{
		{target: "/api/ok?q=1", want: ""},
		{target: "/api", want: ""},
		{target: "/api/ok", method: "HEAD", want: ""},
		{target: "/a/../api/ok", want: scripts.DenyPath},
		{target: "/api/../private", want: scripts.DenyPath},
		{target: "/api/%2e%2e/private", want: scripts.DenyPath},
		{target: "/api/..;/private", want: scripts.DenyPath},
		{target: "/api/%2e%2e;x/private", want: scripts.DenyPath},
		{target: "/api/%c0%ae%c0%ae/private", want: scripts.DenyPath},
		{target: "/api/%252e%252e/private", want: scripts.DenyPath},
		{target: "/api/a%2fb", want: scripts.DenyPath},
		{target: "/api/a%5cb", want: scripts.DenyPath},
		{target: "/api/a%00", want: scripts.DenyPath},
		{target: "/api//x", want: scripts.DenyPath},
		{target: "//evil.example.com/api/ok", want: scripts.DenyPath},
		{target: "http://evil.example.com/api/ok", want: scripts.DenyPath},
		{target: "/api/a\\b", want: scripts.DenyPath},
		{target: "/api/a\nb", want: scripts.DenyPath},
		{target: "/apix", want: scripts.DenyPrefix},
		{target: "/private", want: scripts.DenyPrefix},
		{target: "/api/ok?a=%0a", want: scripts.DenyQuery},
		{target: "/api/ok?" + strings.Repeat("a", 5000), want: scripts.DenyQuery},
		{target: "/api/ok?k=" + sysKey, want: scripts.DenySecretInURL},
		{target: "/api/ok", method: "POST", want: scripts.DenyMethod},
		{target: "/api/ok", headers: [][2]string{{"Content-Length", "5"}}, want: scripts.DenyMethod},
		{target: "/api/ok", endpoint: "other", want: scripts.DenyEndpoint},
		{target: "/api/ok", endpoint: "nope", want: scripts.DenyEndpoint},
		{target: "/api/big", want: scripts.DenyResponse},
		{target: "/api/out", want: scripts.DenyRedirect},
		{target: "/api/aside", want: scripts.DenyRedirect},
		{target: "/api/slow", want: scripts.DenyTimeout},
	}
	var reqs []runnerproto.Frame
	for i, c := range cases {
		ep := c.endpoint
		if ep == "" {
			ep = "sys"
		}
		h := append([][2]string{{"Authorization", "Bearer forged"}, {"X-HTTP-Method-Override", "DELETE"}, {"Accept", "text/plain"}}, c.headers...)
		reqs = append(reqs, runnerproto.Frame{ID: int64(i + 1), Endpoint: ep, Method: c.method, Target: c.target, Headers: h})
	}
	got, out := netCall(t, r, []string{"sys"}, reqs)
	for i, c := range cases {
		a := got[int64(i+1)]
		if a.Error != c.want || (c.want == "" && a.Status == 0) {
			t.Errorf("%s %s: got %+v, want %q", c.method, c.target, a, c.want)
		}
	}
	if a := got[1]; a.Body != "hello q=1" {
		t.Errorf("body: %+v", a)
	}
	for _, h := range got[1].Headers {
		if h[0] != "Content-Type" && h[0] != "Content-Length" {
			t.Errorf("header %s passed", h[0])
		}
	}
	// what reached the system: only the allowed requests, with the key of the installation
	for _, req := range u.seen() {
		if req.Header.Get("Authorization") != "Bearer "+sysKey || req.Header.Get("X-HTTP-Method-Override") != "" || req.Method == "POST" {
			t.Errorf("reached the system: %s %s %v", req.Method, req.URL, req.Header)
		}
		if !strings.HasPrefix(req.URL.Path, "/api") {
			t.Errorf("a path outside the prefixes reached the system: %s", req.URL)
		}
	}
	if d := events(out, tools.EventScriptDenied); len(d) != len(cases)-3 {
		t.Errorf("denied events: %d %v", len(d), d)
	}
	if n := events(out, tools.EventScriptNet); len(n) == 0 {
		t.Errorf("no net event: %+v", out.Events)
	}
	if strings.Contains(string(out.Output), sysKey) {
		t.Error("the key reached the script")
	}
}

// Redirects within the endpoint come back as its addresses; a body above the limit is cut after the
// headers; the 51st request of a call is refused.
func TestProxyRedirectsAndLimits(t *testing.T) {
	u := startUpstream(t)
	r := netReplica(t, u)
	got, out := netCall(t, r, []string{"sys"}, []runnerproto.Frame{
		{ID: 1, Endpoint: "sys", Target: "/api/in"},
		{ID: 2, Endpoint: "sys", Target: "/api/stream"},
	})
	if a := got[1]; a.Status != http.StatusFound || len(a.Headers) == 0 || !containsHeader(a.Headers, "Location", "/sys/api/ok?x=1") {
		t.Fatalf("a redirect within the endpoint: %+v", a)
	}
	if a := got[2]; a.Status != http.StatusOK || a.Cut != scripts.DenyResponse || len(a.Body) > 1024 {
		t.Fatalf("a long body: status %d cut %q len %d", a.Status, a.Cut, len(a.Body))
	}
	if l := events(out, tools.EventScriptLimit); len(l) != 1 || l[0]["limit"] != scripts.DenyResponse {
		t.Fatalf("limit events: %v", l)
	}

	r = netReplica(t, u)
	var reqs []runnerproto.Frame
	for i := range 51 {
		reqs = append(reqs, runnerproto.Frame{ID: int64(i + 1), Endpoint: "sys", Target: "/api/ok"})
	}
	got, out = netCall(t, r, []string{"sys"}, reqs)
	refused := 0
	for _, a := range got {
		if a.Error == scripts.DenyRequests {
			refused++
		}
	}
	if refused != 1 {
		t.Fatalf("requests refused past the limit: %d", refused)
	}
	if n := events(out, tools.EventScriptNet); len(n) != 1 || n[0]["requests"] != 50 {
		t.Fatalf("net event: %v", n)
	}
}

// A frame after exit reaches nothing: the core closed the connection.
func TestProxyAfterExit(t *testing.T) {
	u := startUpstream(t)
	r := netReplica(t, u)
	_, _ = netCall(t, r, []string{"sys"}, nil, runnerproto.Frame{T: runnerproto.THTTPReq, ID: 1, Endpoint: "sys", Method: "GET", Target: "/api/ok"})
	time.Sleep(200 * time.Millisecond)
	if n := len(u.seen()); n != 0 {
		t.Fatalf("%d requests after exit reached the system", n)
	}
}

func containsHeader(hs [][2]string, name, value string) bool {
	for _, h := range hs {
		if h[0] == name && h[1] == value {
			return true
		}
	}
	return false
}
