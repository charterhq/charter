package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/metrics"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func scrape(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func wants(t *testing.T, text string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains("\n"+text, "\n"+l+"\n") {
			t.Errorf("no line %q", l)
		}
	}
}

// What a core counts of itself; a class the installation does not name does not make a series.
func TestOwnNumbers(t *testing.T) {
	m := metrics.New("1.2.3", 20, []string{"fast"})
	for class, err := range map[string]error{"fast": nil, "made-up-1": fmt.Errorf("x: %w", driver.ErrRateLimited), "made-up-2": driver.ErrTimeout, "made-up-3": driver.ErrRejected,
		"made-up-4": context.Canceled, "made-up-5": errors.New("boom")} {
		m.ModelCall(class, err, 3*time.Second)
	}
	m.RunStarted()
	m.RunFinished("ok", 40*time.Second)
	m.TakenOver(2)
	m.ShipFailed()
	text := scrape(t, m)
	wants(t, text, `charter_build_info{version="1.2.3"} 1`, `charter_steps_limit 20`, `charter_runs_started_total 1`, `charter_runs_finished_total{status="ok"} 1`,
		`charter_run_duration_seconds_bucket{status="ok",le="30"} 0`, `charter_run_duration_seconds_bucket{status="ok",le="60"} 1`,
		`charter_takeovers_total 2`, `charter_journal_ship_errors_total 1`,
		`charter_model_calls_total{class="fast",result="ok"} 1`, `charter_model_calls_total{class="other",result="rate_limited"} 1`,
		`charter_model_calls_total{class="other",result="timeout"} 1`, `charter_model_calls_total{class="other",result="rejected"} 1`,
		`charter_model_calls_total{class="other",result="cancelled"} 1`, `charter_model_calls_total{class="other",result="error"} 1`)
	if strings.Contains(text, "made-up") || strings.Contains(text, "charter_installation") {
		t.Errorf("a class of a package, or numbers nobody read, are told")
	}
	var none *metrics.Metrics // an installation without metrics
	none.RunStarted()
	none.RunFinished("ok", 0)
	none.ModelCall("fast", nil, 0)
	none.TakenOver(1)
	none.ShipFailed()
	none.Gauge("x", "x", nil)
}

// The numbers of the installation come from the database, go away when they are old, and the core tells its own
// without the database.
func TestInstallationNumbers(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	for _, q := range []string{
		`INSERT INTO river_job (kind, args, state, max_attempts, scheduled_at) SELECT 'charter_run_step', '{}', 'available', 5, now() - interval '90 seconds' FROM generate_series(1, 3)`,
		`INSERT INTO river_job (kind, args, state, max_attempts, scheduled_at) VALUES ('charter_canary', '{}', 'available', 5, now()), ('charter_run_step', '{}', 'scheduled', 5, now() + interval '1 hour')`,
		`INSERT INTO core_replicas (id, host, version, schema, state, seen_at) VALUES ('a', 'h', '1', 76, 'running', now()), ('b', 'h', '1', 76, 'draining', now()), ('c', 'h', '1', 76, 'running', now() - interval '2 minutes')`,
		`INSERT INTO script_pools (name, owner, updated_by) VALUES ('default', 'file', 'pat'), ('empty', 'file', 'pat')`,
		`INSERT INTO script_runners (instance, pool, runtimes, version, egress, core, state) VALUES ('r1', 'default', '{python3}', '1', 'closed', 'a', 'idle'), ('r2', 'empty', '{python3}', '1', 'closed', 'a', 'away')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	m := metrics.New("1", 20, nil)
	if err := m.Read(ctx, pool, true); err != nil {
		t.Fatal(err)
	}
	text := scrape(t, m)
	wants(t, text, `charter_installation_queue_jobs{kind="step"} 3`, `charter_installation_queue_jobs{kind="other"} 1`,
		`charter_installation_cores{state="running"} 1`, `charter_installation_cores{state="draining"} 1`, `charter_installation_cores{state="lost"} 1`,
		`charter_installation_runners{pool="default"} 1`, `charter_installation_runners{pool="empty"} 0`,
		`charter_installation_script_queue_oldest_seconds 0`, `charter_installation_journal_lag_seconds 0`, `charter_database_up 1`)
	if !regexp.MustCompile(`charter_installation_queue_oldest_seconds\{kind="step"\} (9\d|1[01]\d)(\.|\n)`).MatchString(text) {
		t.Error("the oldest step does not wait for a minute and a half")
	}

	pool.Close()
	if err := m.Read(ctx, pool, true); err == nil {
		t.Fatal("read without a database")
	}
	wants(t, scrape(t, m), `charter_database_up 0`, `charter_installation_queue_jobs{kind="step"} 3`)
	metrics.Age(m)
	if text = scrape(t, m); strings.Contains(text, "charter_installation") {
		t.Error("old numbers of the installation are told")
	}
	wants(t, text, `charter_steps_limit 20`, `charter_database_up 0`)
}
