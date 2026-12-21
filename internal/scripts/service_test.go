package scripts_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/scripts"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

const (
	tokQA     = "runner-token-qa-000001"
	tokOther  = "runner-token-ot-000001"
	agentA    = "case-tracer"
	agentB    = "req-review"
	agentNone = "nobody"
)

func settings() config.Scripts {
	return config.Scripts{Listen: ":0", Runners: map[string]string{tokQA: "qa", tokOther: "other"},
		QueueWait: 3 * time.Second, AgentCalls: 2, MaxArgs: 1 << 20, MaxFiles: 1 << 20,
		Default: config.ScriptLimits{Timeout: 10 * time.Second, CPU: 5 * time.Second, Memory: 64 << 20, Output: 1 << 20},
		Max:     config.ScriptLimits{Timeout: time.Minute, CPU: time.Minute, Memory: 256 << 20, Output: 4 << 20}}
}

func snapshot() *integration.Snapshot {
	return integration.NewSnapshot(integration.Snapshot{Pools: map[string]*integration.Pool{
		"qa":    {Name: "qa", Agents: []string{agentA, agentB}},
		"other": {Name: "other", Agents: []string{"someone-else"}},
	}})
}

// replica is one replica of the core: a service and its listener.
type replica struct {
	svc *scripts.Service
	url string
}

func newReplica(t *testing.T, pool *pgxpool.Pool) replica {
	t.Helper()
	svc := scripts.New(pool, settings(), snapshot, nil)
	ctx, cancel := context.WithCancel(tenant.Background())
	t.Cleanup(cancel)
	svc.Start(ctx)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	return replica{svc: svc, url: "ws" + strings.TrimPrefix(srv.URL, "http") + runnerproto.Path}
}

// fakeRunner connects again and again and answers each call with do(start); no sandbox.
type fakeRunner struct {
	mu     sync.Mutex
	starts []runnerproto.Frame
}

func runFake(t *testing.T, url, token string, runtimes []string, do func(runnerproto.Frame) runnerproto.Frame) *fakeRunner {
	t.Helper()
	fr := &fakeRunner{}
	ctx, cancel := context.WithCancel(tenant.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	instance := uuid.NewString()
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + token}}})
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			c.SetReadLimit(runnerproto.MaxStartFrame)
			b, _ := runnerproto.Encode(runnerproto.Frame{T: runnerproto.THello, Instance: instance, Runtimes: runtimes, Version: "test", Egress: "closed"})
			_ = c.Write(ctx, websocket.MessageText, b)
			_, msg, err := c.Read(ctx)
			if err != nil {
				_ = c.CloseNow()
				continue
			}
			st, _ := runnerproto.Decode(msg)
			for i := 0; i < len(st.Inputs); { // the files of the call, as a runner gathers them
				_, msg, err := c.Read(ctx)
				if err != nil {
					break
				}
				f, _ := runnerproto.Decode(msg)
				st.Inputs[i].Data = append(st.Inputs[i].Data, f.Data...)
				if f.End {
					i++
				}
			}
			fr.mu.Lock()
			fr.starts = append(fr.starts, st)
			fr.mu.Unlock()
			ex := do(st)
			ex.T = runnerproto.TExit
			b, _ = runnerproto.Encode(ex)
			_ = c.Write(ctx, websocket.MessageText, b)
			_, _, _ = c.Read(ctx) // until the core closes
			_ = c.CloseNow()
		}
	}()
	return fr
}

func echo(st runnerproto.Frame) runnerproto.Frame {
	return runnerproto.Frame{Code: 0, Stdout: st.Stdin, DurationMS: 5}
}

func fn(name, runtime string) driver.ScriptFunction {
	files := []driver.ScriptFile{{Path: "main.py", Text: "print(1)\n"}}
	return driver.ScriptFunction{Name: name, Runtime: runtime, Entry: "main.py", Files: files, Digest: "sha256:test"}
}

func scope(agent string) driver.ToolScope {
	return driver.ToolScope{Agent: agent, Scenario: "s", Version: "1.0.0", Via: driver.ViaLoop}
}

// waitCalls waits until n calls are in state: a test that sleeps instead races the queue under load.
func waitCalls(t *testing.T, pool *pgxpool.Pool, state string, n int) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		var got int
		if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM script_calls WHERE state = $1`, state).Scan(&got); err == nil && got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %d calls %s", n, state)
}

func waitRunner(t *testing.T, svc *scripts.Service, n int) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		st, err := svc.Status(tenant.Background())
		if err == nil && len(st.Runners) >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %d runners connected", n)
}

func TestCallAcrossReplicas(t *testing.T) {
	pool := testdb.New(t)
	a, b := newReplica(t, pool), newReplica(t, pool)
	runFake(t, b.url, tokQA, []string{"python3"}, echo)
	waitRunner(t, a.svc, 1)
	out, err := a.svc.Call(tenant.Background(), scope(agentA), fn("wordcount", "python3"), json.RawMessage(`{"text":"a b"}`), nil)
	var got map[string]string
	if err != nil || out.Failure != "" || json.Unmarshal(out.Output, &got) != nil || got["text"] != "a b" {
		t.Fatalf("call: %+v %v", out, err)
	}
	if out.Events[len(out.Events)-1].Kind != tools.EventScriptCall {
		t.Fatalf("events: %+v", out.Events)
	}
	var left int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM script_calls`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d calls left in the table", left)
	}
}

func TestOutcomes(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame {
		switch string(st.Stdin) {
		case `"fail"`:
			return runnerproto.Frame{Code: 3, StderrTail: "bad input"}
		case `"limit"`:
			return runnerproto.Frame{Code: -1, Limit: runnerproto.LimitMemory}
		case `"text"`:
			return runnerproto.Frame{Stdout: []byte("plain words\n")}
		}
		return echo(st)
	})
	waitRunner(t, r.svc, 1)
	for _, tc := range []struct{ args, failure, want string }{
		{`"fail"`, "exit", "code 3:\nbad input"},
		{`"limit"`, "limit", "limit exceeded: memory"},
		{`"text"`, "", `"plain words\n"`},
	} {
		out, err := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(tc.args), nil)
		if err != nil || out.Failure != tc.failure || (tc.failure != "" && !strings.Contains(out.Text, tc.want)) || (tc.failure == "" && string(out.Output) != tc.want) {
			t.Fatalf("%s: %+v %v", tc.args, out, err)
		}
	}
}

func TestRunnerMissingAndBusy(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	out, err := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "runner_missing" || out.Events[0].Kind != tools.EventScriptRunnerMissing {
		t.Fatalf("no runner: %+v %v", out, err)
	}
	// a runner of another runtime is no runner for this one
	runFake(t, r.url, tokQA, []string{"node"}, echo)
	waitRunner(t, r.svc, 1)
	if out, _ := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil); out.Failure != "runner_missing" {
		t.Fatalf("runtime: %+v", out)
	}
	// a busy runner: the second call waits out the queue
	release := make(chan struct{})
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame { <-release; return echo(st) })
	waitRunner(t, r.svc, 2)
	go func() {
		_, _ = r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil)
	}()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	out, err = r.svc.Call(tenant.Background(), scope(agentB), fn("f", "python3"), json.RawMessage(`{}`), nil)
	close(release)
	if err != nil || out.Failure != "busy" || time.Since(start) < 2*time.Second {
		t.Fatalf("busy: %+v %v after %s", out, err, time.Since(start))
	}
}

func TestPoolsDecide(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	other := runFake(t, r.url, tokOther, []string{"python3"}, echo)
	waitRunner(t, r.svc, 1)
	// the only runner is of a pool without the agent: none for it
	if out, _ := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil); out.Failure != "runner_missing" {
		t.Fatalf("other pool: %+v", out)
	}
	other.mu.Lock()
	n := len(other.starts)
	other.mu.Unlock()
	if n != 0 {
		t.Fatal("a runner of another pool took the call")
	}
}

func TestFairOrder(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	var mu sync.Mutex
	var order []string
	gate := make(chan struct{}, 100)
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame {
		<-gate
		mu.Lock()
		order = append(order, string(st.Stdin))
		mu.Unlock()
		return echo(st)
	})
	waitRunner(t, r.svc, 1)
	var wg sync.WaitGroup
	call := func(agent, arg string) {
		defer wg.Done()
		_, _ = r.svc.Call(tenant.Background(), scope(agent), fn("f", "python3"), json.RawMessage(arg), nil)
	}
	wg.Add(1)
	go call(agentA, `"a0"`) // taken first: the runner holds it at the gate
	waitCalls(t, pool, "running", 1)
	for i := 1; i <= 4; i++ {
		wg.Add(1)
		go call(agentA, `"a`+string(rune('0'+i))+`"`)
		waitCalls(t, pool, "queued", i) // queued one by one: their order is the order of creation
	}
	wg.Add(1)
	go call(agentB, `"b"`)
	waitCalls(t, pool, "queued", 5)
	for i := 0; i < 6; i++ {
		gate <- struct{}{}
	}
	wg.Wait()
	// B was served longest ago (never): it goes right after the call A had already
	if len(order) != 6 || order[1] != `"b"` {
		t.Fatalf("order %v", order)
	}
}

func TestCancelAndDeadline(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	hold := make(chan struct{})
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame { <-hold; return echo(st) })
	t.Cleanup(func() { close(hold) }) // before the runner stops: it waits here
	waitRunner(t, r.svc, 1)
	ctx, cancel := context.WithTimeout(tenant.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := r.svc.Call(ctx, scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil); err == nil {
		t.Fatal("a cancelled call returned no error")
	}
	var states []string
	rows, _ := pool.Query(tenant.Background(), `SELECT state || ':' || COALESCE(error, '') FROM script_calls`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		states = append(states, s)
	}
	rows.Close()
	sort.Strings(states)
	if len(states) > 0 && !slices.Contains(states, "failed:cancelled") {
		t.Fatalf("states after a cancel: %v", states)
	}
}

func TestStatus(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	runFake(t, r.url, tokQA, []string{"python3"}, echo)
	waitRunner(t, r.svc, 1)
	st, err := r.svc.Status(tenant.Background())
	if err != nil || !st.Listen || len(st.Runners) != 1 || st.Runners[0].Pool != "qa" || st.Runners[0].Egress != "closed" {
		t.Fatalf("status %+v %v", st, err)
	}
}

func TestListenerRefuses(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	for _, tc := range []struct {
		token string
		code  int
	}{{"", 401}, {"wrong-token-0000000001", 401}} {
		_, resp, err := websocket.Dial(tenant.Background(), r.url, &websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + tc.token}}})
		if err == nil || resp == nil || resp.StatusCode != tc.code {
			t.Fatalf("token %q: %v %v", tc.token, resp, err)
		}
	}
	// a token whose pool the registry does not have
	svc := scripts.New(pool, settings(), func() *integration.Snapshot { return integration.NewSnapshot(integration.Snapshot{}) }, nil)
	srv := httptest.NewServer(svc.Handler())
	defer srv.Close()
	_, resp, err := websocket.Dial(tenant.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+runnerproto.Path,
		&websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + tokQA}}})
	if err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatalf("unknown pool: %v %v", resp, err)
	}
}

func TestOverhead(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame { return runnerproto.Frame{Stdout: []byte("1")} })
	waitRunner(t, r.svc, 1)
	var took []time.Duration
	for i := 0; i < 20; i++ {
		start := time.Now()
		if out, err := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil); err != nil || out.Failure != "" {
			t.Fatalf("call %d: %+v %v", i, out, err)
		}
		took = append(took, time.Since(start))
		waitRunner(t, r.svc, 1)
	}
	slices.Sort(took)
	if p95 := took[18]; p95 > 300*time.Millisecond {
		t.Fatalf("p95 of the overhead %s, want under 300ms (SC-003): %v", p95, took)
	}
}

// A call gets the answers it refers to as files whole: 300 KB and 4 MiB of text whose runes cross the
// edges of the input frames reach the runner with their hashes (spec 017).
func TestCallInputs(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	runFake(t, r.url, tokQA, []string{"python3"}, func(st runnerproto.Frame) runnerproto.Frame {
		var got []map[string]any
		for _, in := range st.Inputs {
			sum := sha256.Sum256(in.Data)
			got = append(got, map[string]any{"name": in.Name, "bytes": len(in.Data), "sha256": hex.EncodeToString(sum[:]), "want": in.SHA256})
		}
		b, _ := json.Marshal(got)
		return runnerproto.Frame{Stdout: b}
	})
	waitRunner(t, r.svc, 1)
	small := []byte(strings.Repeat("x", 300_000))
	big := []byte(" " + strings.Repeat("я", 2<<20)) // 4 MiB + 1: every edge of a frame falls inside a rune
	var inputs []tools.ScriptInput
	for name, text := range map[string][]byte{"cases": small, "export": big} {
		sum := sha256.Sum256(text)
		inputs = append(inputs, tools.ScriptInput{Name: name, Ref: "s1", SHA256: sum[:], Text: text})
	}
	out, err := r.svc.Call(tenant.Background(), scope(agentA), fn("trace", "python3"), json.RawMessage(`{}`), inputs)
	if err != nil || out.Failure != "" {
		t.Fatalf("call: %+v %v", out, err)
	}
	var got []struct {
		Name, SHA256, Want string
		Bytes              int
	}
	if err := json.Unmarshal(out.Output, &got); err != nil || len(got) != 2 {
		t.Fatalf("output %s: %v", out.Output, err)
	}
	for _, g := range got {
		if g.SHA256 != g.Want || (g.Name == "export" && g.Bytes != len(big)) || (g.Name == "cases" && g.Bytes != len(small)) {
			t.Fatalf("input %+v", g)
		}
	}
}
