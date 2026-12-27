package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// What a core takes with every step at work: the numbers of the guide (Settings, Steps at once).
// CHARTER_TEST_LOAD=1 runs it. The events carry 30 KB, the model streams 8 KB over 5 seconds.
func TestLoadOfWorkers(t *testing.T) {
	if os.Getenv("CHARTER_TEST_LOAD") == "" {
		t.Skip("CHARTER_TEST_LOAD is not set")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	bin := buildCore(t)
	for _, workers := range []int{20, 100, 500} {
		t.Run(strconv.Itoa(workers), func(t *testing.T) {
			pool := testdb.New(t)
			tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}})
			applyTracker(t, pool, tracker.URL)
			var asked, most, dialed atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				n := asked.Add(1)
				defer asked.Add(-1)
				for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
				}
				w.Header().Set("Content-Type", "text/event-stream")
				part := func(text, finish string) {
					_, _ = fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q},"finish_reason":%s}]}`+"\n\n", text, finish)
					w.(http.Flusher).Flush()
				}
				part(`{"summary":"`, "null")
				for range 50 {
					time.Sleep(100 * time.Millisecond)
					part(strings.Repeat("disk full ", 16), "null")
				}
				part(`"}`, `"stop"`)
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					dialed.Add(1)
				}
			}
			srv.Start()
			defer srv.Close()
			core := startCore(t, bin, append(coreEnv(pool, srv.URL), "CHARTER_WORKERS="+strconv.Itoa(workers))...)
			var p proxy
			p.add(core)

			events := workers * 3
			body := strings.Repeat("the disk of the host is full; ", 1000)
			began := time.Now()
			var wg sync.WaitGroup
			var next atomic.Int64
			for range 8 {
				wg.Go(func() {
					for i := next.Add(1); int(i) <= events; i = next.Add(1) {
						if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d,"text":%q}`, i, body)); err != nil {
							t.Error(err)
						}
					}
				})
			}
			var rss, conns, left int
			for deadline := time.Now().Add(80 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				if out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(core.cmd.Process.Pid)).Output(); err == nil {
					kb, _ := strconv.Atoi(strings.TrimSpace(string(out)))
					rss = max(rss, kb/1024)
				}
				var now int
				if err := pool.QueryRow(tenant.Background(), `SELECT (SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()),
					$1 - (SELECT count(*) FROM runs WHERE state = 'done')`, events).Scan(&now, &left); err != nil {
					t.Fatal(err)
				}
				conns = max(conns, now-int(pool.Stat().TotalConns()))
				if left == 0 {
					break
				}
			}
			wg.Wait()
			var ok int
			_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM runs WHERE status = 'ok'`).Scan(&ok)
			lost := strings.Count(core.text(), "steps of the attempt are not written")
			t.Logf("%d workers: %d of %d runs ok in %s, %d calls of the model at once over %d connections, %d MB, %d connections to the database, %d attempts lost steps",
				workers, ok, events, time.Since(began).Round(time.Second/10), most.Load(), dialed.Load(), rss, conns, lost)
			if ok != events || int(most.Load()) != workers || lost > 0 {
				t.Errorf("want every run ok, %d calls at once and no step lost", workers)
			}
		})
	}
}

// What long lists of changes take when they are more than the places of a core, and how long a short run waits among
// them: a step gives its place back after every change. CHARTER_TEST_LOAD=1 runs it.
func TestLoadOfChanges(t *testing.T) {
	if os.Getenv("CHARTER_TEST_LOAD") == "" {
		t.Skip("CHARTER_TEST_LOAD is not set")
	}
	const key, workers, long, steps, short = "a-key-of-the-tracker-0123", 20, 40, 50, 20
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool, ctx := testdb.New(t), tenant.Background()
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=50ms"})
	applyTracker(t, pool, tracker.URL)
	schema := json.RawMessage(`{"type":"object","required":["summary"]}`)
	many := run.Scenario{Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "act", OutputSchema: schema}
	var list []run.ActionStep
	for i := range steps {
		list = append(list, run.ActionStep{ID: fmt.Sprintf("s%d", i), Function: "jira.create_issue"})
	}
	many.SetActions(list, nil)
	p, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": many, "quick": {Name: "quick", Level: 2, ModelClass: "balanced", Autonomy: "advise", OutputSchema: schema}},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage", "quick"}, Status: run.ConnActive}}})
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.1.0", "many", p); err != nil {
		t.Fatal(err)
	}
	model, _ := slowModel(t, 200*time.Millisecond)
	var up proxy
	up.add(startCore(t, buildCore(t), append(coreEnv(pool, model), "CHARTER_WORKERS="+strconv.Itoa(workers))...))
	send := func(scenario string, n int) {
		t.Helper()
		for i := range n {
			if err := up.post("/v1/launches/raw?agent=alert-triage&scenario="+scenario+"&connection=sre", fmt.Sprintf(`{"n":%d,"at":%d}`, i, time.Now().UnixNano())); err != nil {
				t.Fatal(err)
			}
		}
	}
	left := func(scenario string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM runs WHERE state <> 'done' AND scenario = $1`, scenario).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	until := func(scenario string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Minute); left(scenario) > 0; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d runs of %s do not end", left(scenario), scenario)
			}
		}
	}
	send("quick", short)
	until("quick")
	began := time.Now()
	send("triage", long)
	for tracker.Count("create_issue") < workers {
		time.Sleep(20 * time.Millisecond)
	}
	send("quick", short)
	until("quick")
	busy := left("triage")
	until("triage")
	took := time.Since(began)
	var ok, once int
	var alone, among float64
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM runs WHERE scenario = 'triage' AND status = 'ok' AND changes_done = $1),
		(SELECT count(*) FROM drafts WHERE state = 'done'),
		(SELECT max(extract(epoch FROM finished_at - received_at)) FROM runs WHERE scenario = 'quick' AND received_at < $2),
		(SELECT max(extract(epoch FROM finished_at - received_at)) FROM runs WHERE scenario = 'quick' AND received_at >= $2)`, steps, began).Scan(&ok, &once, &alone, &among); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d runs of %d changes over %d places in %s: %.0f changes a second; a short run takes %.1fs at most alone and %.1fs among them (%d long ones were still at work)",
		long, steps, workers, took.Round(time.Second/10), float64(long*steps)/took.Seconds(), alone, among, busy)
	if n := tracker.Count("create_issue"); ok != long || once != long*steps || n != long*steps {
		t.Errorf("%d runs ok, %d changes kept, %d made; want %d and %d", ok, once, n, long, long*steps)
	}
	if busy == 0 {
		t.Error("the short runs met nothing at work")
	}
}
