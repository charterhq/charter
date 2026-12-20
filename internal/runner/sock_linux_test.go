//go:build linux

package runner

import (
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
)

//go:embed testdata/http_probe.py
var httpProbe string

// pyModule is charter_http as the image has it; make test-runner mounts deploy/runner at /py.
const pyModule = "/py/charter_http.py"

// A call whose function reads endpoints gets the socket of the call: its requests go to the core as
// http_req frames as written, the answers come back, a refusal is a status with X-Charter-Denied, a cut
// body reads as broken. A call without endpoints has no socket.
func TestCallSocket(t *testing.T) {
	c := inContainer(t)
	module, err := os.ReadFile(pyModule)
	if err != nil {
		t.Skip("no charter_http at " + pyModule + ": make test-runner")
	}
	var mu sync.Mutex
	var reqs []runnerproto.Frame
	var relay *Relay
	relay = NewRelay(func(f runnerproto.Frame) error {
		mu.Lock()
		reqs = append(reqs, f)
		mu.Unlock()
		// the core of the test: /api/ok answers, /api/cut is cut by a limit, anything else is refused
		go func() {
			path, query, _ := strings.Cut(f.Target, "?")
			switch {
			case f.Endpoint == "sys" && path == "/api/ok":
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Status: 200, Headers: [][2]string{{"Content-Type", "text/plain"}}})
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Data: []byte("hello " + query)})
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, End: true})
			case f.Endpoint == "sys" && path == "/api/cut":
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Status: 200})
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Data: []byte(strings.Repeat("x", 100))})
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Error: "limit:response", End: true})
			default:
				relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Error: "prefix"})
			}
		}()
		return nil
	})
	files := []runnerproto.File{{Path: "main.py", Data: httpProbe}, {Path: "charter_http.py", Data: string(module)}}
	lim := testLimits
	ex := c.RunWith(tenant.Background(), runnerproto.Frame{T: runnerproto.TStart, Runtime: "python3", Entry: "main.py",
		Files: files, Limits: &lim, Endpoints: []string{"sys"}}, relay)
	if err := c.Clean(); err != nil {
		t.Fatalf("not clean after the call: %v", err)
	}
	if ex.Code != 0 {
		t.Fatalf("script: code %d %s %s", ex.Code, ex.Limit, ex.StderrTail)
	}
	var out struct {
		Sock   string `json:"sock"`
		OK     []any  `json:"ok"`
		Denied []any  `json:"denied"`
		Cut    string `json:"cut"`
		URLlib string `json:"urllib"`
	}
	if err := json.Unmarshal(ex.Stdout, &out); err != nil {
		t.Fatalf("output %s: %v", ex.Stdout, err)
	}
	if out.Sock != "/work/call/http.sock" || out.OK[0] != 200.0 || out.OK[1] != "hello q=1" || out.URLlib != "hello " {
		t.Fatalf("answers: %+v", out)
	}
	if out.Denied[0] != 403.0 || out.Denied[1] != "prefix" || out.Denied[2] != "prefix" || out.Cut != "broken" {
		t.Fatalf("refusal and cut: %+v", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 4 || reqs[0].Endpoint != "sys" || reqs[0].Target != "/api/ok?q=1" || reqs[0].Method != "GET" || reqs[0].ID != 1 || reqs[3].ID != 4 {
		t.Fatalf("requests: %+v", reqs)
	}

	// without endpoints there is no socket
	ex = call(t, c, "import os; print(os.environ.get('CHARTER_HTTP_SOCK', 'none'), os.path.exists('/work/call/http.sock'))", testLimits)
	if strings.TrimSpace(string(ex.Stdout)) != "none False" {
		t.Fatalf("a call without endpoints: %q %s", ex.Stdout, ex.StderrTail)
	}
}

func TestSplitEndpoint(t *testing.T) {
	for uri, want := range map[string][2]string{
		"/wiki/rest/x?a=1": {"wiki", "/rest/x?a=1"},
		"/wiki":            {"wiki", "/"},
		"/wiki?a=1":        {"wiki", "/?a=1"},
		"http://x/y":       {"", "http://x/y"},
	} {
		if e, tg := splitEndpoint(uri); e != want[0] || tg != want[1] {
			t.Errorf("%s: %s %s", uri, e, tg)
		}
	}
}

// Requests opened at once by the threads of a script reach the core with growing ids: the core ends a
// call whose ids do not grow.
func TestRelayIDsGrow(t *testing.T) {
	var mu sync.Mutex
	var ids []int64
	var relay *Relay
	relay = NewRelay(func(f runnerproto.Frame) error {
		mu.Lock()
		ids = append(ids, f.ID)
		mu.Unlock()
		go relay.Deliver(runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Error: "prefix"})
		return nil
	})
	var wg sync.WaitGroup
	for range 200 {
		script, relayEnd := net.Pipe()
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer func() { _ = relayEnd.Close() }()
			relay.handle(tenant.Background(), relayEnd)
		}()
		go func() {
			defer wg.Done()
			_, _ = io.WriteString(script, "GET /sys/api HTTP/1.1\r\nHost: x\r\n\r\n")
			_, _ = io.Copy(io.Discard, script)
		}()
	}
	wg.Wait()
	for i := 1; i < len(ids); i++ {
		if ids[i] <= ids[i-1] {
			t.Fatalf("id %d after %d", ids[i], ids[i-1])
		}
	}
	if len(ids) != 200 {
		t.Fatalf("%d requests", len(ids))
	}
}
