package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// rolls is how many times TestRollingUpdate replaces the core: CHARTER_TEST_ROLLS, 4 without it.
func rolls(t *testing.T) int {
	v := os.Getenv("CHARTER_TEST_ROLLS")
	if v == "" {
		return 4
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// slowModel answers like a provider, after a while.
func slowModel(t *testing.T, longest time.Duration) (string, *atomic.Int64) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(300*time.Millisecond + rand.N(longest)):
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"{\"summary\":\"Disk full\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls
}

func buildCore(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agentd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func coreEnv(pool *pgxpool.Pool, model string) []string {
	return []string{"CHARTER_DATABASE_URL=" + pool.Config().ConnString(), "CHARTER_API_TOKENS=ops:a-token-of-the-test", "CHARTER_PLATFORM=ops",
		"CHARTER_MODEL_URL=" + model, "CHARTER_MODEL_KEY=x", "CHARTER_MODEL=m"}
}

type coreProcess struct {
	url  string
	cmd  *exec.Cmd
	log  *os.File
	done chan error
}

func (c *coreProcess) ready() bool {
	return c.answers("/readyz") == http.StatusOK
}

// answers is the status of the core at path, 0 when it does not answer.
func (c *coreProcess) answers(path string) int {
	resp, err := (&http.Client{Timeout: time.Second}).Get(c.url + path)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func startCore(t *testing.T, bin string, env ...string) *coreProcess {
	t.Helper()
	return startCoreAt(t, "/readyz", bin, env...)
}

// startCoreAt waits for the core to answer 200 at path.
func startCoreAt(t *testing.T, path, bin string, env ...string) *coreProcess {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c := &coreProcess{url: "http://" + addr, cmd: exec.Command(bin, "serve"), done: make(chan error, 1)}
	if c.log, err = os.CreateTemp(t.TempDir(), "core"); err != nil {
		t.Fatal(err)
	}
	c.cmd.Env = append(append(os.Environ(), "CHARTER_LISTEN="+addr), env...)
	c.cmd.Stderr = c.log
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.done <- c.cmd.Wait() }()
	t.Cleanup(func() { _ = c.cmd.Process.Kill() })
	for deadline := time.Now().Add(30 * time.Second); c.answers(path) != http.StatusOK; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the core does not start:\n%s", c.text())
		}
	}
	return c
}

func (c *coreProcess) text() string {
	b, _ := os.ReadFile(c.log.Name())
	return string(b)
}

// proxy sends requests to a core that says it is ready, as a balancer in front of the cores does.
type proxy struct {
	mu    sync.Mutex
	cores []*coreProcess
	up    *coreProcess
}

func (p *proxy) watch(ctx context.Context) {
	for ctx.Err() == nil {
		p.mu.Lock()
		cores := append([]*coreProcess(nil), p.cores...)
		p.mu.Unlock()
		for i := len(cores) - 1; i >= 0; i-- {
			if cores[i].ready() {
				p.mu.Lock()
				p.up = cores[i]
				p.mu.Unlock()
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (p *proxy) add(c *coreProcess) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cores = append(p.cores, c)
	if p.up == nil {
		p.up = c
	}
}

func (p *proxy) post(path, body string) error {
	p.mu.Lock()
	up := p.up
	p.mu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, up.url+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer a-token-of-the-test")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusAccepted {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, b)
	}
	return nil
}

func applyTracker(t *testing.T, pool *pgxpool.Pool, url string) {
	t.Helper()
	ctx := tenant.Background()
	p, _ := json.Marshal(run.Package{
		Scenarios: map[string]run.Scenario{"triage": {Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "act", Action: "jira.create_issue",
			OutputSchema: json.RawMessage(`{"type":"object","required":["summary"]}`)}},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive}},
	})
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "abc123", p); err != nil {
		t.Fatal(err)
	}
	store, err := secret.NewStore(secret.StoreConfig{Masker: secret.NewSet(nil)})
	if err != nil {
		t.Fatal(err)
	}
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + url + `"}
mcp_servers:
  - name: jira
    url: ` + url + `/mcp
    refs: [jira]
    auth: {type: header, scheme: Bearer, secret: jira-token}
access:
  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action, approval: any}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		integration.Env{Store: store, Check: checkServer}); err != nil {
		t.Fatal(err)
	}
}

// One core replaces another again and again while events keep coming: every other time the old one waits for its
// work, in between it gives it away after a second. Nothing is lost, nothing fails, every change is made once and
// no request is refused.
func TestRollingUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool := testdb.New(t)
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=400ms"})
	applyTracker(t, pool, tracker.URL)
	model, calls := slowModel(t, 4*time.Second)
	bin := buildCore(t)
	env := func(drain string) []string {
		return append(coreEnv(pool, model), "CHARTER_DRAIN_NOTICE=500ms", "CHARTER_DRAIN_TIMEOUT="+drain)
	}
	drains := []string{"1m", "1s"}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var p proxy
	core := startCore(t, bin, env(drains[0])...)
	p.add(core)
	go p.watch(ctx)
	var sent atomic.Int64
	var refused []string
	fed := make(chan struct{})
	feed, enough := context.WithCancel(ctx)
	go func() {
		defer close(fed)
		for i := 0; feed.Err() == nil; i++ {
			if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d}`, i)); err != nil {
				refused = append(refused, err.Error())
			} else {
				sent.Add(1)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	n := rolls(t)
	for i := 1; i <= n; i++ {
		time.Sleep(2 * time.Second)
		next := startCore(t, bin, env(drains[i%2])...)
		p.add(next)
		_ = core.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-core.done:
			if err != nil {
				t.Fatalf("roll %d: the old core ended with %v:\n%s", i, err, core.text())
			}
		case <-time.After(70 * time.Second):
			t.Fatalf("roll %d: the old core does not end:\n%s", i, core.text())
		}
		core = next
	}
	enough()
	<-fed
	count := func(q string) (n int64) {
		t.Helper()
		if err := pool.QueryRow(tenant.Background(), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(60 * time.Second); count(`SELECT count(*) FROM runs WHERE state <> 'done'`) > 0 && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
	}
	ok, handed := count(`SELECT count(*) FROM runs WHERE state = 'done' AND status = 'ok'`), count(`SELECT count(*) FROM journal_events WHERE kind = 'run.handed_over'`)
	t.Logf("%d rolls, %d events, %d runs ok, %d changes, %d steps handed over, the model asked %d times", n, sent.Load(), ok, tracker.Count("create_issue"), handed, calls.Load())
	if len(refused) > 0 {
		t.Errorf("%d requests refused: %v", len(refused), refused[0])
	}
	if ok != sent.Load() {
		var why string
		_ = pool.QueryRow(tenant.Background(), `SELECT string_agg(DISTINCT state || ' ' || status || ' ' || error, '; ') FROM runs WHERE status <> 'ok'`).Scan(&why)
		t.Errorf("%d events, %d runs ok: %s", sent.Load(), ok, why)
	}
	if got := int64(tracker.Count("create_issue")); got != sent.Load() {
		t.Errorf("%d events made %d changes", sent.Load(), got)
	}
	if handed == 0 {
		t.Error("no step was handed over: the test did not see what it is for")
	}
	if cores := count(`SELECT count(*) FROM core_replicas`); cores != 1 {
		t.Errorf("%d rows of cores", cores)
	}
}

// A core with nothing to do ends at once; one at work waits for it, answers meanwhile that it is leaving, and a
// second signal ends the wait: the step goes back to the queue.
func TestSignals(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool := testdb.New(t)
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}})
	applyTracker(t, pool, tracker.URL)
	asked := make(chan struct{}, 10)
	model := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		<-r.Context().Done()
	}))
	defer model.Close()
	bin := buildCore(t)
	ends := func(c *coreProcess, within time.Duration) {
		t.Helper()
		select {
		case err := <-c.done:
			if err != nil {
				t.Fatalf("ended with %v:\n%s", err, c.text())
			}
		case <-time.After(within):
			t.Fatalf("does not end in %s:\n%s", within, c.text())
		}
	}
	for _, env := range [][]string{nil, {"CHARTER_RUNNER_LISTEN=127.0.0.1:0", "CHARTER_RUNNER_TOKENS=default:a-token-of-the-runners"}} {
		idle := startCore(t, bin, append(coreEnv(pool, model.URL), env...)...)
		_ = idle.cmd.Process.Signal(syscall.SIGTERM)
		ends(idle, 5*time.Second)
	}

	busy := startCore(t, bin, coreEnv(pool, model.URL)...)
	p := proxy{up: busy}
	if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", `{"n":1}`); err != nil {
		t.Fatal(err)
	}
	<-asked
	_ = busy.cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(time.Second)
	if busy.ready() {
		t.Fatal("a leaving core says it is ready")
	}
	if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", `{"n":2}`); err != nil {
		t.Fatalf("a leaving core refuses an event: %v", err)
	}
	select {
	case err := <-busy.done:
		t.Fatalf("the core did not wait for its step: %v", err)
	default:
	}
	_ = busy.cmd.Process.Signal(syscall.SIGTERM)
	ends(busy, 10*time.Second)
	var handed, waiting int
	if err := pool.QueryRow(tenant.Background(), `SELECT (SELECT count(*) FROM journal_events WHERE kind = 'run.handed_over'),
		(SELECT count(*) FROM river_job WHERE kind = 'charter_run_step' AND state = 'available')`).Scan(&handed, &waiting); err != nil {
		t.Fatal(err)
	}
	if handed != 1 || waiting != 2 {
		t.Fatalf("%d steps handed over, %d wait for a core", handed, waiting)
	}
}
