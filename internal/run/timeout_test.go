package run_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/drivers/bifrost/bifrosttest"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// gatewayRun runs one triage through the model driver against a fake gateway and returns its status,
// its error and how many calls the gateway got.
func gatewayRun(t *testing.T, pool *pgxpool.Pool, delivery string, replies ...bifrosttest.Reply) (string, string, int) {
	t.Helper()
	g := bifrosttest.New(replies...)
	t.Cleanup(g.Close)
	drv, _, _, _ := stub.Set(nil)
	drv.Model = bifrost.New(bifrost.Config{URL: g.URL, Key: "k", Classes: map[string]string{"balanced": "x"}, IdleTimeout: time.Second})
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	}()
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope(delivery, "fp-"+delivery))
	if err != nil {
		t.Fatal(err)
	}
	status := waitDone(t, pool, id)
	var text string
	if err := pool.QueryRow(tenant.Background(), `SELECT error FROM runs WHERE id = $1`, id).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return status, text, g.Calls()
}

var (
	gwTimeout = bifrosttest.Reply{Status: 504, Body: "<html>Gateway Timeout</html>"}
	gwDown    = bifrosttest.Reply{Status: 503, Body: "unavailable"}
	gwOK      = bifrosttest.Reply{Parts: bifrosttest.Text(`{"verdict":"noise"}`, 3, `{"prompt_tokens":1,"completion_tokens":1}`)}
)

// A model timeout is repeated once: the second one in the stage fails the run with the cause and the
// number of attempts. Transient failures are repeated as before.
func TestModelTimeoutRetriedOnce(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	for _, c := range []struct {
		name     string
		replies  []bifrosttest.Reply
		status   string
		attempts string
		calls    int
	}{
		{"timeout twice", []bifrosttest.Reply{gwTimeout, gwTimeout}, run.StatusFailed, "2 attempts", 2},
		{"transient then ok", []bifrosttest.Reply{gwDown, gwDown, gwOK}, run.StatusOK, "", 3},
		{"timeout then ok", []bifrosttest.Reply{gwTimeout, gwOK}, run.StatusOK, "", 2},
		{"transient then two timeouts", []bifrosttest.Reply{gwDown, gwTimeout, gwTimeout}, run.StatusFailed, "3 attempts", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, text, calls := gatewayRun(t, pool, strings.ReplaceAll(c.name, " ", "-"), c.replies...)
			if status != c.status || calls != c.calls {
				t.Fatalf("status %q, calls %d, error %q", status, calls, text)
			}
			if c.attempts != "" && (!strings.Contains(text, "model timeout") || !strings.Contains(text, c.attempts)) {
				t.Fatalf("error %q", text)
			}
		})
	}
}

// The step limit is a model timeout too: one repeat, then the run reaches failed even though the job's
// context has ended.
func TestStepLimitFailsAfterTwo(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	slow := []driver.StepEvent{{Kind: driver.ToolAnswered}}
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{slow, slow, slow, slow, slow},
		Pause: map[driver.StepEventKind]time.Duration{driver.ToolAnswered: 3 * time.Second}}
	drv, _, _, _ := stub.Set(model)
	cfg := testConfig()
	cfg.RetryPolicy, cfg.StepTimeout = nowRetry{}, time.Second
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
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("limit", "fp-limit"))
	if err != nil {
		t.Fatal(err)
	}
	status := waitDone(t, pool, id)
	var text string
	_ = pool.QueryRow(tenant.Background(), `SELECT error FROM runs WHERE id = $1`, id).Scan(&text)
	if status != run.StatusFailed || model.CallCount() != 2 || !strings.Contains(text, "model timeout") || !strings.Contains(text, "2 attempts") {
		t.Fatalf("status %q, calls %d, error %q", status, model.CallCount(), text)
	}
	// River settles the last job just after the run is done: no step job is left to run it again
	waitFor(t, "no step jobs left", func() bool {
		var jobs int
		_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM river_job WHERE kind = 'charter_run_step' AND args->>'run_id' = $1
			AND state IN ('available','scheduled','retryable','running')`, id).Scan(&jobs)
		return jobs == 0
	})
	if model.CallCount() != 2 {
		t.Fatalf("the step ran again: %d calls", model.CallCount())
	}
}
