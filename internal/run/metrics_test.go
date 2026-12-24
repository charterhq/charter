package run_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/metrics"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// Runs and calls of the model are counted once each, and nothing in the numbers names an agent, a run or a text.
func TestMetricsOfRuns(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	m := metrics.New("1", 20, []string{"balanced"})
	scrape := func() string {
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{sc004Events()}})
	cfg := testConfig()
	cfg.Metrics = m
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	const runs = 5
	var series int
	for i := range runs {
		id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("d%d", i), fmt.Sprintf("o%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, id)
		waitFor(t, "the run is counted", func() bool {
			return strings.Contains(scrape(), fmt.Sprintf("charter_runs_finished_total{status=\"ok\"} %d\n", i+1))
		})
		if text := scrape(); i == 0 {
			series = strings.Count(text, "\ncharter_")
		} else if n := strings.Count(text, "\ncharter_"); n != series {
			t.Fatalf("%d series after %d runs, %d after the first", n, i+1, series)
		}
		if strings.Contains(scrape(), id) {
			t.Fatal("a run is named")
		}
	}
	text := scrape()
	for _, l := range []string{"charter_runs_started_total 5", `charter_model_calls_total{class="balanced",result="ok"} 3`, `charter_run_duration_seconds_count{status="ok"} 5`} {
		if !strings.Contains(text, "\n"+l+"\n") {
			t.Errorf("no line %q", l)
		}
	}
	if strings.Contains(text, "alert-triage") {
		t.Error("an agent is named")
	}
}
