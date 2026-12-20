package run_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// warnings counts what the engine logs at WARN.
type warnings struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnings) Enabled(context.Context, slog.Level) bool { return true }
func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		w.mu.Lock()
		w.msgs = append(w.msgs, r.Message)
		w.mu.Unlock()
	}
	return nil
}
func (w *warnings) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnings) WithGroup(string) slog.Handler      { return w }

func (w *warnings) count(msg string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, m := range w.msgs {
		if m == msg {
			n++
		}
	}
	return n
}

// startWith starts an engine on a driver set the test shapes: an installation without some drivers.
func startWith(t *testing.T, pool *pgxpool.Pool, drv driver.Set, log *warnings) *run.Engine {
	t.Helper()
	cfg := testConfig()
	if log != nil {
		cfg.Logger = slog.New(log)
	}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng
}

// attempts is the most attempts any step of the run took.
func attempts(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(tenant.Background(), `SELECT coalesce(max(attempt), 0) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND outcome IS NOT NULL`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func count(t *testing.T, pool *pgxpool.Pool, query, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(tenant.Background(), query, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestModelNotConfigured(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(nil)
	drv.Model = driver.NotConfiguredModel{Missing: []string{"CHARTER_MODEL_URL", "CHARTER_MODEL_KEY"}}
	eng := startWith(t, pool, drv, nil)

	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "CHARTER_MODEL_URL") {
		t.Fatalf("error %q does not name the setting", e)
	}
	if n := attempts(t, pool, id); n != 1 {
		t.Fatalf("attempts %d, want 1", n)
	}
}

func TestChannelNotConfigured(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Channels = map[string]driver.Channel{}
	log := &warnings{}
	eng := startWith(t, pool, drv, log)
	ctx := tenant.Background()

	// a message from a chat has a place to answer in: without a chat driver the run fails
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "channels not configured") {
		t.Fatalf("error %q", e)
	}
	if n := attempts(t, pool, id); n != 1 {
		t.Fatalf("attempts %d, want 1", n)
	}
	// the failure notice has nowhere to go either: one warning, the run still recorded
	if n := log.count("failure notice not delivered"); n != 1 {
		t.Fatalf("failure notice warnings %d", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.failure_notice'
		AND data ->> 'delivered' = 'false' AND data ->> 'status' = 'failed' AND data ->> 'error' <> ''`, id); n != 1 {
		t.Fatalf("undelivered notice events %d", n)
	}

	// a launch without a place to answer keeps the answer in the run
	id, _, err = eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if n := count(t, pool, `SELECT count(*) FROM runs WHERE id = $1 AND output ->> 'verdict' = 'noise'`, id); n != 1 {
		t.Fatal("answer not kept in the run")
	}
}

func TestActionToolsNotConfigured(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	drv.Tools = tools.New(tools.Config{}) // an installation without an integrations file
	eng := startWith(t, pool, drv, nil)

	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "tools not configured") {
		t.Fatalf("error %q", e)
	}
	if n := attempts(t, pool, id); n != 1 {
		t.Fatalf("attempts %d, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM artifacts WHERE run_id = $1`, id) +
		count(t, pool, `SELECT count(*) FROM drafts WHERE run_id = $1`, id); n != 0 {
		t.Fatalf("artifacts or drafts written: %d", n)
	}
	if ch.PostCount() != 1 {
		t.Fatalf("people not told: posts %d", ch.PostCount())
	}
}

func TestChatApprovalWithoutChannel(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	drv, tools, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	drv.Channels = map[string]driver.Channel{}
	eng := startWith(t, pool, drv, nil)

	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if n := count(t, pool, `SELECT count(*) FROM drafts WHERE run_id = $1`, id) +
		count(t, pool, `SELECT count(*) FROM waits WHERE run_id = $1`, id); n != 0 {
		t.Fatalf("drafts or waits written: %d", n)
	}
	if tools.CallCount() != 0 {
		t.Fatalf("action called %d times", tools.CallCount())
	}
}

// Without a journal store besides Postgres the run is the record: nothing waits in the outbox.
func TestNoJournalStore(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Journal = nil
	eng := startWith(t, pool, drv, nil)

	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_outbox WHERE run_id = $1`, id); n != 0 {
		t.Fatalf("outbox rows %d", n)
	}
}

// With ClickHouse the outbox keeps a week of shipped records; without it the outbox of an earlier
// configuration is dropped at start.
func TestOutboxCleanup(t *testing.T) {
	pool := newDB(t)
	ids := finishedRuns(t, pool, 3)
	exec(t, pool, `UPDATE journal_outbox SET shipped_at = now() - interval '8 days' WHERE run_id = $1`, ids[0])
	exec(t, pool, `UPDATE journal_outbox SET shipped_at = now() - interval '1 day' WHERE run_id = $1`, ids[1])
	exec(t, pool, `UPDATE journal_outbox SET shipped_at = NULL WHERE run_id = $1`, ids[2])
	outbox := func(id string) int {
		return count(t, pool, `SELECT count(*) FROM journal_outbox WHERE run_id = $1`, id)
	}

	drv, _, _, j := stub.Set(&stub.Model{})
	startWith(t, pool, drv, nil)
	waitFor(t, "old shipped records deleted", func() bool { return outbox(ids[0]) == 0 && j.Count() >= 1 })
	if outbox(ids[1]) != 1 || outbox(ids[2]) != 1 {
		t.Fatal("a young or just shipped record is deleted")
	}

	drv.Journal = nil
	startWith(t, pool, drv, nil)
	var n int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM journal_outbox`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("outbox rows %d after a start without ClickHouse: %v", n, err)
	}
}

// SC-005: without ClickHouse the core keeps nothing per run in memory. CHARTER_TEST_LOAD=1 runs it.
func TestMemoryWithoutJournal(t *testing.T) {
	if os.Getenv("CHARTER_TEST_LOAD") == "" {
		t.Skip("CHARTER_TEST_LOAD is not set")
	}
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Journal = nil
	cfg := testConfig()
	cfg.Workers = 50
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	batch := func(from, n int) {
		for i := from; i < from+n; i++ {
			if _, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope(fmt.Sprintf("m%d", i), fmt.Sprintf("o%d", i))); err != nil {
				t.Fatal(err)
			}
		}
		waitLong(t, "runs done", func() bool {
			var left int
			_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM runs WHERE state <> 'done'`).Scan(&left)
			return left == 0
		})
	}
	batch(0, 2000)
	before := heap()
	batch(2000, 8000)
	after := heap()
	t.Logf("heap after 2000 runs %d KiB, after 10000 %d KiB", before/1024, after/1024)
	if after > before+8<<20 {
		t.Fatalf("heap grew by %d KiB over 8000 runs", (after-before)/1024)
	}
}

func waitLong(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}
