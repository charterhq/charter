package scripts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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

const canary = "canary-key-7f3a9c41e2d8b605"

// SC-002: the key of an endpoint reaches the system and nothing else. A script reads the endpoint, the
// call goes the whole way – guard, queue, runner, proxy – and the key is in no frame the runner got, not
// in what the model reads, not in the events of the journal, not in the log of the core.
func TestCanary(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	testdb.Agent(t, pool, agentA, uuid.Nil)
	var mu sync.Mutex
	var keys []string
	sys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title": "a page"}`))
	}))
	defer sys.Close()

	t.Setenv("CHARTER_SECRET_SYS", canary)
	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: sys-token, ref: "env:CHARTER_SECRET_SYS", origin: "` + sys.URL + `"}
scripts:
  pools:
    - {name: qa, agents: [` + agentA + `]}
http_endpoints:
  - {name: sys, url: "` + sys.URL + `", auth: {type: header, scheme: Bearer, secret: sys-token}, prefixes: [/api/], agents: [` + agentA + `]}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		integration.Env{Store: store}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := scripts.New(pool, settings(), live.Snapshot, log)
	svc.Keys, svc.Masker = store, mask
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	svc.Start(sctx)
	srv := httptest.NewServer(svc.Handler())
	defer srv.Close()
	g := tools.New(tools.Config{Live: live, Store: store, Masker: mask, Scripts: svc, Log: log})
	j := &journal{}
	g.SetEvents(j)

	// the runner: its script reads the page, tries the key header of its own and prints the answer
	var frames bytes.Buffer
	var fmu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, _, err := websocket.Dial(sctx, "ws"+strings.TrimPrefix(srv.URL, "http")+runnerproto.Path,
			&websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + tokQA}}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(runnerproto.MaxStartFrame)
		write := func(f runnerproto.Frame) {
			b, _ := runnerproto.Encode(f)
			_ = c.Write(sctx, websocket.MessageText, b)
		}
		read := func() runnerproto.Frame {
			_, b, err := c.Read(sctx)
			if err != nil {
				return runnerproto.Frame{}
			}
			fmu.Lock()
			frames.Write(b)
			fmu.Unlock()
			f, _ := runnerproto.Decode(b)
			return f
		}
		write(runnerproto.Frame{T: runnerproto.THello, Instance: uuid.NewString(), Runtimes: []string{"python3"}, Version: "test", Egress: "closed"})
		read() // start
		write(runnerproto.Frame{T: runnerproto.THTTPReq, ID: 1, Endpoint: "sys", Method: "GET", Target: "/api/page"})
		var body []byte
		for {
			f := read()
			if f.T == "" {
				return
			}
			if f.T == runnerproto.THTTPRes && f.Error != "" {
				body = []byte(`{"denied": "` + f.Error + `"}`)
				break
			}
			body = append(body, f.Data...)
			if f.T == runnerproto.THTTPBody && f.End {
				break
			}
		}
		write(runnerproto.Frame{T: runnerproto.TExit, Stdout: body, StderrTail: "read " + string(body), DurationMS: 3})
		read()
	}()
	waitRunner(t, svc, 1)

	f := fn("page", "python3")
	f.Endpoints = []string{"sys"}
	s := driver.ToolScope{RunID: uuid.NewString(), Agent: agentA, Scenario: "s", Declared: []string{"script.*"}, Via: driver.ViaLoop,
		Version: "1.0.0", Functions: []driver.ScriptFunction{f}}
	out, err := g.Call(ctx, s, "script.page", json.RawMessage(`{}`))
	<-done
	if err != nil || !strings.Contains(string(out), "a page") {
		t.Fatalf("call: %s %v", out, err)
	}
	mu.Lock()
	if len(keys) != 1 || keys[0] != "Bearer "+canary {
		t.Fatalf("the system got %v", keys)
	}
	mu.Unlock()
	events, _ := json.Marshal(j.evs)
	fmu.Lock()
	defer fmu.Unlock()
	for where, text := range map[string]string{"frames of the runner": frames.String(), "what the model reads": string(out),
		"events": string(events), "log of the core": logs.String()} {
		if strings.Contains(text, canary) {
			t.Errorf("the key is in the %s", where)
		}
	}
	if !strings.Contains(string(events), tools.EventScriptNet) {
		t.Errorf("no net event: %s", events)
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM script_calls`).Scan(&left)
	if left != 0 {
		t.Errorf("%d calls left in the table", left)
	}
	_ = scripts.DenyPath
}
