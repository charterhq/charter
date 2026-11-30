package run_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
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
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng
}

// attempts is the most attempts any step of the run took.
func attempts(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(max(attempt), 0) FROM run_steps WHERE run_id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func count(t *testing.T, pool *pgxpool.Pool, query, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, id).Scan(&n); err != nil {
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

	id, _, err := eng.Accept(context.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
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
	ctx := context.Background()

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
	drv.Tools = driver.NotConfiguredTools{Missing: []string{"CHARTER_MCP_URL"}}
	eng := startWith(t, pool, drv, nil)

	id, _, err := eng.Accept(context.Background(), "alert-triage", "triage", replied("d1", "fp1"))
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

	id, _, err := eng.Accept(context.Background(), "alert-triage", "triage", replied("d1", "fp1"))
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

	id, _, err := eng.Accept(context.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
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
