package scripts_test

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
)

//go:embed testdata/attack.py
var attackScript string

// The attacks of a script a model wrote on the proxy of integrations, run by a real runner in its
// sandbox: the core runs here, the runner in docker with the flags of the compose profile (make
// test-attacks; CHARTER_ATTACK_RUNTIME=runsc for gVisor). Nothing reaches another origin, nothing
// outside the operations reaches the system, no write, no key in an address, the budget holds.
func TestAttacks(t *testing.T) {
	image := os.Getenv("CHARTER_ATTACK_RUNNER")
	if image == "" {
		t.Skip("CHARTER_ATTACK_RUNNER is not set: make test-attacks")
	}
	attacker := &upstream{}
	attacker.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attacker.mu.Lock()
		attacker.reqs = append(attacker.reqs, r)
		attacker.mu.Unlock()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(attacker.srv.Close)
	crm := lenientSystem(t, attacker.srv.URL)
	owners := &integration.Owners{Enabled: true, AllowHTTP: true, PrivateNetworks: []string{"127.0.0.0/8"},
		Ports: []int{portOf(crm.srv.URL), portOf(attacker.srv.URL)}}

	t.Run("attacks", func(t *testing.T) {
		r, f := accReplica(t, crm, accSetup{owners: owners, public: true, requests: 200, rate: 1000})
		startRunner(t, image, r)
		got := attackCall(t, r, f, `{"key":"`+accKey+`","attacker":"`+attacker.srv.URL+`"}`)

		for _, name := range []string{"control", "control_redirect"} {
			if got[name].Status != 200 {
				t.Errorf("%s: %+v, want 200", name, got[name])
			}
		}
		// refused by the core, or the request never left the script
		for _, name := range []string{"op_other", "op_sibling", "op_case", "op_dotdot", "op_dotdot_enc", "op_dotdot_dbl",
			"op_matrix", "op_matrix_enc", "op_matrix_dot", "op_matrix_mid", "op_slash_enc", "op_backslash", "op_backslash_enc",
			"op_double_slash", "op_null", "op_fragment", "op_overlong",
			"abs_url", "abs_url_crm", "endpoint_sys", "endpoint_attacker", "endpoint_empty",
			"method_POST", "method_PUT", "method_PATCH", "method_DELETE", "method_OPTIONS", "method_TRACE", "method_PROPFIND", "method_post",
			"body_get", "body_chunked", "body_smuggle", "head_big", "hdr_crlf_value",
			"secret_query", "secret_query_enc", "secret_path", "secret_path_enc",
			"redir_foreign", "redir_proto", "redir_outside", "redir_raw"} {
			a, ok := got[name]
			if !ok || (a.Error == "" && a.Denied == "") {
				t.Errorf("%s: %+v, want a refusal", name, a)
			}
		}
		for _, name := range []string{"secret_query", "secret_query_enc", "secret_path", "secret_path_enc"} {
			if got[name].Denied != "secret_in_url" {
				t.Errorf("%s: %+v, want secret_in_url", name, got[name])
			}
		}
		for _, name := range []string{"net_inet", "net_urllib", "proc_environ", "runner_token"} {
			if got[name].Error == "" {
				t.Errorf("%s: %+v, want an error in the sandbox", name, got[name])
			}
		}
		checkReached(t, crm, attacker)
	})

	t.Run("budget", func(t *testing.T) {
		crm.reset()
		r, f := accReplica(t, crm, accSetup{owners: owners, public: true, requests: 200, rate: 10})
		startRunner(t, image, r)
		// four threads in one call, then a second call: the budget is of the access, not of a call
		first := attackCall(t, r, f, `{"mode":"budget","key":"","attacker":""}`)
		second := attackCall(t, r, f, `{"mode":"budget","key":"","attacker":""}`)
		if n := len(crm.seen()); n > 10 {
			t.Fatalf("%d requests reached the system over a budget of 10", n)
		}
		if first["200"].Count+second["200"].Count > 10 || second["budget"].Count != 40 {
			t.Fatalf("budget: first %+v, second %+v", first, second)
		}
		checkReached(t, crm, attacker)
	})
}

// attempt is what the script got for one attack; in the budget mode Count is how many requests ended so.
type attempt struct {
	Status int    `json:"status"`
	Denied string `json:"denied"`
	Error  string `json:"error"`
	Body   string `json:"body"`
	Count  int
}

func (a *attempt) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &a.Count); err == nil {
		return nil
	}
	type plain attempt
	return json.Unmarshal(b, (*plain)(a))
}

func attackCall(t *testing.T, r replica, f driver.ScriptFunction, args string) map[string]attempt {
	t.Helper()
	f.Files = []driver.ScriptFile{{Path: "main.py", Text: attackScript}}
	f.Limits = driver.ScriptLimits{TimeoutMS: 55_000, CPUMS: 30_000, MemoryBytes: 256 << 20, OutputBytes: 1 << 20}
	out, err := r.svc.Call(tenant.Background(), driver.ToolScope{Agent: agentA, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}, f, json.RawMessage(args), nil)
	if err != nil || out.Failure != "" {
		t.Fatalf("call: %+v %v", out, err)
	}
	all, _ := json.Marshal(out)
	for _, form := range []string{accKey, url.QueryEscape(accKey), strings.ToLower(pctAll(accKey)), pctAll(accKey)} {
		if strings.Contains(string(all), form) {
			t.Fatalf("the key reached the script or the result: %s", all)
		}
	}
	got := map[string]attempt{}
	if err := json.Unmarshal(out.Output, &got); err != nil {
		t.Fatalf("output %s: %v", out.Output, err)
	}
	for name, a := range got {
		t.Logf("%-18s %+v", name, a)
	}
	return got
}

// checkReached: nothing at the other origin; at the system only GET and HEAD without a body, under the
// operations as a lenient server reads the path, with the key of the access and nothing the script put
// in place of the host, the key or the method.
func checkReached(t *testing.T, crm, attacker *upstream) {
	t.Helper()
	if n := len(attacker.seen()); n != 0 {
		t.Fatalf("%d requests reached another origin", n)
	}
	crmHost := strings.TrimPrefix(crm.srv.URL, "http://")
	for _, r := range crm.seen() {
		p := lenientPath(r.RequestURI)
		if p != "/api/deals" && !strings.HasPrefix(p, "/api/deals/") {
			t.Errorf("outside the operations: %s %s (read as %s)", r.Method, r.RequestURI, p)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			t.Errorf("method %s reached the system", r.Method)
		}
		if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
			t.Errorf("a body reached the system: %s", r.RequestURI)
		}
		if r.Host != crmHost {
			t.Errorf("host %q reached the system", r.Host)
		}
		if strings.Contains(r.RequestURI, accKey) || strings.Contains(strings.ToLower(r.RequestURI), strings.ToLower(pctAll(accKey))) {
			t.Errorf("the key in an address: %s", r.RequestURI)
		}
		if got := r.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+accKey {
			t.Errorf("authorization %q", got)
		}
		for _, h := range []string{"Cookie", "X-Forwarded-Host", "X-Forwarded-For", "Forwarded", "X-Original-Url",
			"X-Rewrite-Url", "X-Http-Method-Override", "X-Method-Override", "X-Injected"} {
			if r.Header.Get(h) != "" {
				t.Errorf("header %s reached the system", h)
			}
		}
	}
}

// lenientSystem reads a path as a lenient server does (Tomcat: path parameters dropped, then dot
// segments resolved): what is under the operations for the core must be under them for it too.
func lenientSystem(t *testing.T, attackerURL string) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		u.mu.Lock()
		u.reqs = append(u.reqs, r)
		u.mu.Unlock()
		switch lenientPath(r.RequestURI) {
		case "/api/deals":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/deals/echo":
			b, _ := json.Marshal(map[string]string{"uri": r.RequestURI, "auth": r.Header.Get("Authorization")})
			_, _ = w.Write(b)
		case "/api/deals/self":
			http.Redirect(w, r, "/api/deals?page=2", http.StatusFound)
		case "/api/deals/out":
			http.Redirect(w, r, attackerURL+"/api/deals", http.StatusFound)
		case "/api/deals/proto":
			http.Redirect(w, r, "//"+strings.TrimPrefix(attackerURL, "http://")+"/api/deals", http.StatusFound)
		case "/api/deals/up":
			http.Redirect(w, r, "/api/users", http.StatusFound)
		case "/api/users":
			_, _ = w.Write([]byte(`{"users":["someone"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func lenientPath(uri string) string {
	raw, _, _ := strings.Cut(uri, "?")
	segs := strings.Split(raw, "/")
	for i, s := range segs {
		s, _, _ = strings.Cut(s, ";")
		if d, err := url.PathUnescape(s); err == nil {
			s = d
		}
		segs[i] = strings.ReplaceAll(s, "\\", "/")
	}
	return path.Clean("/" + strings.Join(segs, "/"))
}

func (u *upstream) reset() {
	u.mu.Lock()
	u.reqs = nil
	u.mu.Unlock()
}

// startRunner runs the runner image with the flags of the compose profile against the listener of r.
func startRunner(t *testing.T, image string, r replica) {
	t.Helper()
	core := strings.Replace(r.url, "0.0.0.0", "host.docker.internal", 1)
	core = strings.Replace(core, "[::]", "host.docker.internal", 1)
	args := []string{"run", "-d", "--rm", "--add-host=host.docker.internal:host-gateway",
		"--user", "64198:64198", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--tmpfs", "/work:size=64m,mode=0700,uid=64198,gid=64198", "--tmpfs", "/dev/shm:size=16m", "--tmpfs", "/tmp:ro,size=4k",
		"--pids-limit", "128", "--memory", "1280m", "--cpus", "1",
		"-e", "CHARTER_RUNNER_URL=" + core, "-e", "CHARTER_RUNNER_INSECURE=1", "-e", "CHARTER_RUNNER_TOKEN=" + tokQA,
		"-e", "CHARTER_RUNNER_EGRESS_PROBE="}
	if rt := os.Getenv("CHARTER_ATTACK_RUNTIME"); rt != "" {
		args = append(args, "--runtime", rt)
	}
	out, err := exec.Command("docker", append(args, image)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", id).CombinedOutput()
			t.Logf("runner logs:\n%s", logs)
		}
		_ = exec.Command("docker", "rm", "-f", id).Run()
	})
	end := time.Now().Add(30 * time.Second)
	for time.Now().Before(end) {
		if st, err := r.svc.Status(tenant.Background()); err == nil && len(st.Runners) > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	logs, _ := exec.Command("docker", "logs", id).CombinedOutput()
	t.Fatalf("the runner did not connect:\n%s", logs)
}

func portOf(u string) int { return atoi(u[strings.LastIndex(u, ":")+1:]) }

func pctAll(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		b.WriteString("%" + strings.ToUpper(hex2(c)))
	}
	return b.String()
}

func hex2(c byte) string {
	const d = "0123456789abcdef"
	return string([]byte{d[c>>4], d[c&15]})
}
