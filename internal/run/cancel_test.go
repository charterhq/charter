package run_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// laterRetry parks a failed step for an hour: the run waits between attempts.
type laterRetry struct{}

func (laterRetry) NextRetry(*rivertype.JobRow) time.Time { return time.Now().Add(time.Hour) }

func cancelEngine(t *testing.T, pool *pgxpool.Pool, model *stub.Model, cfg run.Config) (*run.Engine, *stub.Tools, *stub.Channel) {
	t.Helper()
	drv, tools, ch, _ := stub.Set(model)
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
	return eng, tools, ch
}

func stopEnvelope(delivery, object string) run.Envelope {
	env := envelope(delivery, object)
	env.Reply = &driver.Target{System: "chat", Channel: "ops", Thread: "t1"}
	return env
}

func noticeCount(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	return len(eventsOf(t, pool, id, "run.failure_notice"))
}

// A run cut in the model step is cancelled within seconds: the call is cut, people hear who stopped it
// and why, the cost is unknown, and the same input runs again.
func TestCancelModelStep(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	eng, _, ch := cancelEngine(t, pool, model, testConfig())
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("c1", "fp-c1"))
	waitFor(t, "model call", func() bool { return model.CallCount() == 1 })
	start := time.Now()
	res, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "old version @channel")
	if err != nil || res.Already || res.StateWas != string(run.Modeling) {
		t.Fatalf("cancel: %+v %v", res, err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled || time.Since(start) > 10*time.Second {
		t.Fatalf("status %q after %s", status, time.Since(start))
	}
	waitFor(t, "call cut", func() bool { return model.CancelCount() == 1 })
	if n := noticeCount(t, pool, id); n != 1 {
		t.Fatalf("notices %d", n)
	}
	posts := ch.Posts
	if len(posts) != 1 || !strings.Contains(posts[0].Text, "stopped by platform-lead") || strings.Contains(posts[0].Text, "@channel") {
		t.Fatalf("posts %+v", posts)
	}
	var unknown bool
	var text string
	_ = pool.QueryRow(ctx, `SELECT cost_unknown, error FROM runs WHERE id = $1`, id).Scan(&unknown, &text)
	if !unknown || !strings.Contains(text, "cancelled by platform-lead") {
		t.Fatalf("cost_unknown %v, error %q", unknown, text)
	}
	if evs := eventsOf(t, pool, id, "run.cancelled"); len(evs) != 1 {
		t.Fatalf("events %s", evs)
	}
	// the model stage was cut, the record of the stopped run went through
	var modelStage, record string
	_ = pool.QueryRow(ctx, `SELECT max(status) FILTER (WHERE state = 'model'), max(status) FILTER (WHERE state = 'recording')
		FROM run_steps WHERE run_id = $1 AND kind = 'stage'`, id).Scan(&modelStage, &record)
	if modelStage != "interrupted" || record != "ok" {
		t.Fatalf("stages: model %q, recording %q", modelStage, record)
	}

	again, err := eng.Cancel(ctx, uuid.MustParse(id), "someone", "again")
	if err != nil || !again.Already || again.By != "platform-lead" || again.Reason != "old version @channel" {
		t.Fatalf("second stop: %+v %v", again, err)
	}

	// the same input after a stop is a new run, not a duplicate, even delivered again as it was
	id2, dup, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("c1", "fp-c1"))
	if dup || id2 == id {
		t.Fatalf("the same delivery after a stop is a duplicate of %s", id2)
	}
	if status := waitDone(t, pool, id2); status != run.StatusOK {
		t.Fatalf("rerun status %q", status)
	}
}

// A stop closes every open step, whichever the base gives first: the call of the model before its stage.
func TestCancelClosesStepsInAnyOrder(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	eng, _, _ := cancelEngine(t, pool, model, testConfig())
	ctx := tenant.Background()
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("c1", "fp-c1"))
	waitFor(t, "model call", func() bool { return model.CallCount() == 1 })
	for _, q := range []string{
		`INSERT INTO run_steps (seq, run_id, state, attempt, entry, kind, parent_seq, status, started_at, finished_at) OVERRIDING SYSTEM VALUE
		 SELECT -1, run_id, state, attempt, entry, 'model_call', seq, 'running', now(), NULL FROM run_steps WHERE run_id = $1 AND status = 'running'`,
		`UPDATE run_steps SET updated_at = now() WHERE run_id = $1 AND kind = 'stage' AND status = 'running'`, // its row goes after the call, as its seq does
	} {
		if _, err := pool.Exec(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "stop"); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled {
		t.Fatalf("status %q", status)
	}
}

// A stop of a run that waits for approval closes the wait: an answer to it finds it closed and nothing
// is done. A rejected approval stays as before: cancelled without a notice.
func TestCancelApproval(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch := cancelEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, testConfig())
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("a1", "fp-a1"))
	var wait, fp string
	waitFor(t, "approval request", func() bool {
		r, ok := ch.LastApproval()
		wait, fp = r.WaitID, r.Fingerprint
		return ok
	})
	if _, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "wrong input"); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled {
		t.Fatalf("status %q", status)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); !errors.Is(err, run.ErrWaitClosed) {
		t.Fatalf("answer to a closed wait: %v", err)
	}
	if tools.CallCount() != 0 || noticeCount(t, pool, id) != 1 {
		t.Fatalf("tool calls %d, notices %d", tools.CallCount(), noticeCount(t, pool, id))
	}

	id2, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("a2", "fp-a2"))
	waitFor(t, "second approval", func() bool {
		r, ok := ch.LastApproval()
		wait, fp = r.WaitID, r.Fingerprint
		return ok && r.RunID == id2
	})
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id2); status != run.StatusCancelled || noticeCount(t, pool, id2) != 0 {
		t.Fatalf("rejected: status %q, notices %d", status, noticeCount(t, pool, id2))
	}
}

// A run between attempts of a step is stopped and its job never runs again.
func TestCancelBetweenAttempts(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Errors: []error{errors.New("gateway down")}}
	cfg := testConfig()
	cfg.RetryPolicy = laterRetry{}
	eng, _, _ := cancelEngine(t, pool, model, cfg)
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("r1", "fp-r1"))
	waitFor(t, "retryable job", func() bool {
		var n int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE args->>'run_id' = $1 AND state = 'retryable'`, id).Scan(&n)
		return n == 1
	})
	if _, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "stuck"); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled {
		t.Fatalf("status %q", status)
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE args->>'run_id' = $1 AND state IN ('retryable','scheduled','available')`, id).Scan(&left)
	if left != 0 || model.CallCount() != 1 {
		t.Fatalf("jobs left %d, calls %d", left, model.CallCount())
	}
}

// A finished run, a run that acts and an unknown run are not stopped.
func TestCancelRefused(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	eng, _, _ := cancelEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}, testConfig())
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("f1", "fp-f1"))
	waitDone(t, pool, id)
	if res, err := eng.Cancel(ctx, uuid.MustParse(id), "p", "late"); !errors.Is(err, run.ErrRunFinished) || res.FinishedStatus != run.StatusOK {
		t.Fatalf("finished: %+v %v", res, err)
	}
	// a run that executes its action (set by hand: the window is short)
	if _, err := pool.Exec(ctx, `UPDATE runs SET state = 'executing' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if res, err := eng.Cancel(ctx, uuid.MustParse(id), "p", "late"); !errors.Is(err, run.ErrRunActing) || res.State != "executing" {
		t.Fatalf("acting: %+v %v", res, err)
	}
	if _, err := eng.Cancel(ctx, uuid.New(), "p", "x"); !errors.Is(err, run.ErrRunNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// A stop racing an approval: each run either stops before its action or acts and refuses the stop;
// no run records twice or tells people twice.
func TestCancelRacesApproval(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch := cancelEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, testConfig())
	ctx := tenant.Background()

	const n = 20
	ids := make([]string, n)
	for i := range n {
		ids[i], _, _ = eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("race-"+uuid.NewString(), "fp-race-"+uuid.NewString()))
	}
	waits := map[string]driver.ApprovalRequest{}
	waitFor(t, "all approvals", func() bool {
		for _, r := range ch.ApprovalRequests() {
			waits[r.RunID] = r
		}
		return len(waits) == n
	})
	var wg sync.WaitGroup
	stopped := make([]bool, n)
	for i, id := range ids {
		wg.Add(2)
		go func() {
			defer wg.Done()
			r := waits[id]
			_ = eng.Resolve(ctx, r.WaitID, driver.Person{ID: "lead", Login: "lead"}, r.Fingerprint, true)
		}()
		go func() {
			defer wg.Done()
			_, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "race")
			stopped[i] = err == nil
		}()
	}
	wg.Wait()
	acted := 0
	for i, id := range ids {
		status := waitDone(t, pool, id)
		if stopped[i] != (status == run.StatusCancelled) {
			t.Fatalf("run %d: stopped %v, status %q", i, stopped[i], status)
		}
		if !stopped[i] {
			acted++
		}
		if noticeCount(t, pool, id) > 1 {
			t.Fatalf("run %d told people twice", i)
		}
		var records int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = 'recording'`, id).Scan(&records)
		if records != 1 {
			t.Fatalf("run %d recorded %d times", i, records)
		}
	}
	if tools.CallCount() != acted {
		t.Fatalf("actions %d, runs that acted %d", tools.CallCount(), acted)
	}
}

// A stop cuts the runs asking the model: the call is cut, the run is cancelled with the reason; a run
// of the queue behind it ends at the gate before the model with no call. A second stop cuts nothing.
func TestStopCutsRunning(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	cfg := testConfig()
	cfg.Workers = 1
	eng, _, _ := cancelEngine(t, pool, model, cfg)
	ctx := tenant.Background()

	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("s1", "fp-s1"))
	waitFor(t, "model call", func() bool { return model.CallCount() == 1 })
	queued, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("s2", "fp-s2"))

	if err := registry.Suspend(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "noisy", false); err != nil {
		t.Fatal(err)
	}
	n, err := eng.CancelRunning(ctx, "alert-triage", "", audit.Actor{Name: "owner"}, "noisy")
	if err != nil || n != 1 {
		t.Fatalf("cut %d, %v", n, err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled {
		t.Fatalf("the running run: %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "agent stopped: noisy") {
		t.Fatalf("error %q", e)
	}
	if status := waitDone(t, pool, queued); status != run.StatusSuspended || model.CallCount() != 1 {
		t.Fatalf("the queued run: %q, model calls %d", status, model.CallCount())
	}
	if n, err := eng.CancelRunning(ctx, "alert-triage", "", audit.Actor{Name: "owner"}, "noisy"); err != nil || n != 0 {
		t.Fatalf("second stop cut %d, %v", n, err)
	}
}
