package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// newDB is a migrated database; after the test the journal of every run holds its invariants.
func newDB(t *testing.T) *pgxpool.Pool {
	pool := testdb.New(t)
	t.Cleanup(func() { checkJournal(t, pool) })
	addPeople(t, pool)
	return pool
}

// people are the accounts of the people of the tests, with fixed ids: as("alice") is alice acting.
var people = map[string]uuid.UUID{
	"alice": uuid.MustParse("00000000-0000-4000-a000-00000000a11c"),
	"bob":   uuid.MustParse("00000000-0000-4000-a000-000000000b0b"),
	"carol": uuid.MustParse("00000000-0000-4000-a000-0000000ca201"),
	"dave":  uuid.MustParse("00000000-0000-4000-a000-00000000da7e"),
}

func addPeople(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for name, id := range people {
		if _, err := pool.Exec(tenant.Background(), `INSERT INTO accounts (id, issuer, subject, username) VALUES ($1, 'https://idp.example', $2, $3)
			ON CONFLICT DO NOTHING`, id, "sub-"+name, name); err != nil {
			t.Fatal(err)
		}
	}
}

// as is a person of the tests acting, with the account.
func as(name string) audit.Actor { return audit.Actor{Name: name, Account: people[name]} }

// checkJournal checks what every path of the engine keeps in run_steps: a closed row has an end, an
// open one has none, a finished run has no open rows, a closed stage without the next stage failed.
func checkJournal(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for what, q := range map[string]string{
		"closed rows without an end":              `SELECT count(*) FROM run_steps WHERE status <> 'running' AND finished_at IS NULL`,
		"bodies of steps without has_body":        `SELECT count(*) FROM run_step_bodies b JOIN run_steps s USING (run_id, seq) WHERE NOT s.has_body`,
		"open rows with an end":                   `SELECT count(*) FROM run_steps WHERE status = 'running' AND (finished_at IS NOT NULL OR outcome IS NOT NULL)`,
		"open rows of finished runs":              `SELECT count(*) FROM run_steps s JOIN runs r ON r.id = s.run_id WHERE r.state = 'done' AND s.status = 'running'`,
		"closed ok stages without the next stage": `SELECT count(*) FROM run_steps WHERE kind = 'stage' AND status = 'ok' AND outcome IS NULL`,
	} {
		var n int
		if err := pool.QueryRow(tenant.Background(), q).Scan(&n); err != nil {
			t.Errorf("journal check %s: %v", what, err)
		} else if n > 0 {
			t.Errorf("journal: %d %s", n, what)
		}
	}
}

func testConfig() run.Config {
	return run.Config{FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond, ShipInterval: 200 * time.Millisecond,
		ScheduleInterval: -1, OrgStopInterval: -1} // tests tick and stop by hand
}

func applyAgent(t *testing.T, pool *pgxpool.Pool, scn run.Scenario) {
	t.Helper()
	pkg, err := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{scn.Name: scn}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Apply(tenant.Background(), pool,
		registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "abc123", pkg); err != nil {
		t.Fatal(err)
	}
}

func startEngine(t *testing.T, pool *pgxpool.Pool, model *stub.Model) (*run.Engine, *stub.Tools, *stub.Channel, *stub.Journal) {
	t.Helper()
	drv, tools, ch, j := stub.Set(model)
	eng, err := run.New(pool, drv, testConfig())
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
	return eng, tools, ch, j
}

func envelope(delivery, object string) run.Envelope {
	return run.Envelope{
		DeliveryID: delivery,
		Trigger:    run.Trigger{Type: "event", Source: "alerts"},
		Connection: "sre",
		Object:     run.Object{Key: object},
		Initiator:  run.Initiator{Kind: "system", ID: "alertmanager"},
		Payload:    json.RawMessage(`{"alertname":"DiskFull","instance":"db01"}`),
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func runState(t *testing.T, pool *pgxpool.Pool, id string) (state, status string) {
	t.Helper()
	if err := pool.QueryRow(tenant.Background(), `SELECT state, status FROM runs WHERE id = $1`, id).Scan(&state, &status); err != nil {
		t.Fatal(err)
	}
	return state, status
}

func waitDone(t *testing.T, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var status string
	waitFor(t, "run done", func() bool {
		var state string
		state, status = runState(t, pool, id)
		return state == string(run.Done)
	})
	return status
}

var advise = run.Scenario{
	Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "advise",
	OutputSchema: json.RawMessage(`{"type":"object","required":["verdict"]}`),
}

func TestHappyPath(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	eng, _, ch, j := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})

	id, dup, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil || dup {
		t.Fatalf("accept: %v dup=%v", err, dup)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if ch.PostCount() != 1 {
		t.Fatalf("posts %d", ch.PostCount())
	}
	var steps int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND outcome IS NOT NULL`, id).Scan(&steps)
	if steps != 8 { // accepted..responding, recording -> done; no approval, no execution
		t.Fatalf("steps %d", steps)
	}
	waitFor(t, "journal shipped", func() bool { return j.Count() == 1 })
}

func TestDuplicateDelivery(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	ctx := tenant.Background()

	first, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("same", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	second, dup, err := eng.Accept(ctx, "alert-triage", "triage", envelope("same", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if !dup || second != first {
		t.Fatalf("duplicate delivery created a new run: dup=%v %s != %s", dup, second, first)
	}
	var runs int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM runs`).Scan(&runs)
	if runs != 1 {
		t.Fatalf("runs %d", runs)
	}
}

func TestIdempotencySkip(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()

	a, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, a)
	b, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp1"))
	if status := waitDone(t, pool, b); status != run.StatusSkipped {
		t.Fatalf("second run status %q", status)
	}
	if model.CallCount() != 1 {
		t.Fatalf("model calls %d", model.CallCount())
	}
}

func TestRestartMidStep(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	blocking := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	drv, _, _, _ := stub.Set(blocking)
	first, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id, _, err := first.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "model step started", func() bool { return blocking.CallCount() == 1 })

	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := first.StopAndCancel(stopCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if state, _ := runState(t, pool, id); state != string(run.Modeling) {
		t.Fatalf("run moved past the model step without a model result: %s", state)
	}

	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	startEngine(t, pool, model)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status after restart %q", status)
	}
	if model.CallCount() != 1 {
		t.Fatalf("second engine model calls %d", model.CallCount())
	}
}

func TestKillSwitch(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	eng, _, ch, _ := startEngine(t, pool, model)
	ctx := tenant.Background()

	if err := registry.Suspend(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "noisy", false); err != nil {
		t.Fatal(err)
	}
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusSuspended {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 0 || ch.PostCount() != 0 {
		t.Fatalf("switched-off agent did work: model=%d posts=%d", model.CallCount(), ch.PostCount())
	}

	if err := registry.Resume(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "fixed"); err != nil {
		t.Fatal(err)
	}
	id2, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	if status := waitDone(t, pool, id2); status != run.StatusOK {
		t.Fatalf("status after resume %q", status)
	}
}

func TestValidationRetry(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`not json`, `{"verdict":"real"}`}}
	eng, _, _, _ := startEngine(t, pool, model)

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 2 {
		t.Fatalf("model calls %d", model.CallCount())
	}
}

func TestValidationInvalid(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"other":1}`}}
	eng, _, ch, _ := startEngine(t, pool, model)

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 3 || ch.PostCount() != 0 {
		t.Fatalf("model=%d posts=%d", model.CallCount(), ch.PostCount())
	}
}

var act = run.Scenario{
	Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "act", Action: "jira.create_issue",
	OutputSchema: json.RawMessage(`{"type":"object","required":["summary"]}`),
	Approval:     &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel", DistinctApprover: true},
}

func TestApprovalByFingerprint(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full on db01"}`}})
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	var req struct{ wait, fp string }
	waitFor(t, "approval request", func() bool {
		r, ok := ch.LastApproval()
		req.wait, req.fp = r.WaitID, r.Fingerprint
		return ok
	})
	if state, _ := runState(t, pool, id); state != string(run.Approving) {
		t.Fatalf("state %s", state)
	}
	if err := eng.Resolve(ctx, req.wait, driver.Person{ID: "lead", Login: "lead"}, "tampered", true); !errors.Is(err, run.ErrFingerprint) {
		t.Fatalf("tampered approval: %v", err)
	}
	if err := eng.Resolve(ctx, req.wait, driver.Person{ID: "alertmanager", Login: "alertmanager"}, req.fp, true); !errors.Is(err, run.ErrSameApprover) {
		t.Fatalf("self approval: %v", err)
	}
	if err := eng.Resolve(ctx, req.wait, driver.Person{ID: "lead", Login: "lead"}, req.fp, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 1 {
		t.Fatalf("tool calls %d", tools.CallCount())
	}
	var artifacts int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM artifacts WHERE run_id = $1`, id).Scan(&artifacts)
	if artifacts != 1 {
		t.Fatalf("artifacts %d", artifacts)
	}
	if err := eng.Resolve(ctx, req.wait, driver.Person{ID: "lead", Login: "lead"}, req.fp, true); !errors.Is(err, run.ErrWaitClosed) {
		t.Fatalf("second resolve: %v", err)
	}
}

func TestApprovalExpires(t *testing.T) {
	pool := newDB(t)
	scn := act
	scn.Approval = &run.Approval{Timeout: run.Duration(time.Second), OnTimeout: "cancel"}
	applyAgent(t, pool, scn)
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusCancelled {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 0 {
		t.Fatalf("action executed without approval: %d", tools.CallCount())
	}
}

// The step timeout of the installation bounds a step: a model call that fits finishes, one that does
// not is cut and the step goes again.
func TestStepTimeout(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	steps := [][]driver.StepEvent{{{Kind: driver.ToolAnswered}}}
	start := func(model *stub.Model) *run.Engine {
		drv, _, _, _ := stub.Set(model)
		cfg := testConfig()
		cfg.StepTimeout = 3 * time.Second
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
	fits := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: steps,
		Pause: map[driver.StepEventKind]time.Duration{driver.ToolAnswered: 2 * time.Second}}
	eng := start(fits)
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("st-1", "fp-st-1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK || fits.CallCount() != 1 {
		t.Fatalf("a 2s call under a 3s step: status %q, calls %d", status, fits.CallCount())
	}

	// the first call blocks past the step timeout: the step is cut, the next attempt answers
	stopCtx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
	if err := eng.StopAndCancel(stopCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	cut := &stub.Model{Outputs: []string{`{"verdict":"noise"}`, `{"verdict":"noise"}`}, Block: true}
	eng = start(cut)
	id, _, err = eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("st-2", "fp-st-2"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK || cut.CallCount() != 2 {
		t.Fatalf("a call past the step timeout: status %q, calls %d", status, cut.CallCount())
	}
}
