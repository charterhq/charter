package run_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// actNow acts without approval: the action runs right after the output is checked.
func actNow() run.Scenario {
	scn := act
	scn.Approval = nil
	return scn
}

// replied is an event that says where to answer, so a failure notice has a place to go.
func replied(delivery, object string) run.Envelope {
	env := envelope(delivery, object)
	env.Reply = &driver.Target{System: "chat", Channel: "ops", Thread: "t1"}
	return env
}

func runError(t *testing.T, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var e string
	_ = pool.QueryRow(tenant.Background(), `SELECT error FROM runs WHERE id = $1`, id).Scan(&e)
	return e
}

func TestActionLostAnswerIsNotRepeated(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	tools.Failures = map[string][]error{"jira.create_issue": {errors.New("connection reset after the request was sent")}}

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 1 {
		t.Fatalf("action called %d times, want once", tools.CallCount())
	}
	if e := runError(t, pool, id); !strings.Contains(e, "outcome unknown") {
		t.Fatalf("error %q", e)
	}
	if ch.PostCount() != 1 {
		t.Fatalf("people not told: posts %d", ch.PostCount())
	}
}

func TestActionNotSentIsRepeated(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	tools.Failures = map[string][]error{"jira.create_issue": {fmt.Errorf("%w: gateway down", driver.ErrNotSent)}}

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 2 {
		t.Fatalf("tool calls %d, want the unsent one and the real one", tools.CallCount())
	}
	var artifacts int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM artifacts WHERE run_id = $1`, id).Scan(&artifacts)
	if artifacts != 1 {
		t.Fatalf("artifacts %d", artifacts)
	}
}

func TestActionToolRefusalIsNotRepeated(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	tools.Failures = map[string][]error{"jira.create_issue": {&driver.ToolError{Text: "project does not exist"}}}

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 1 {
		t.Fatalf("tool calls %d", tools.CallCount())
	}
	if e := runError(t, pool, id); !strings.Contains(e, "project does not exist") {
		t.Fatalf("error %q", e)
	}
}

// waitApproval runs an act scenario up to its approval request.
func waitApproval(t *testing.T, eng *run.Engine, ch *stub.Channel) (id, wait, fp string) {
	t.Helper()
	id, _, _ = eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	waitFor(t, "approval request", func() bool {
		r, ok := ch.LastApproval()
		wait, fp = r.WaitID, r.Fingerprint
		return ok
	})
	return id, wait, fp
}

// A step that died after marking the call, for example with the core, must not call again.
func TestActionInterruptedAttemptIsNotRepeated(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)

	if _, err := pool.Exec(ctx, `UPDATE drafts SET called_at = now() WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 0 {
		t.Fatalf("interrupted action called again: %d", tools.CallCount())
	}
	if e := runError(t, pool, id); !strings.Contains(e, "outcome unknown") {
		t.Fatalf("error %q", e)
	}
}

func TestApprovalAfterSuspendDoesNothing(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)

	if err := registry.Suspend(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "wrong drafts", false); err != nil {
		t.Fatal(err)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); !errors.Is(err, run.ErrSuspended) {
		t.Fatalf("approve after suspend: %v", err)
	}
	if status := waitDone(t, pool, id); status != run.StatusSuspended {
		t.Fatalf("status %q", status)
	}
	if tools.CallCount() != 0 {
		t.Fatalf("action ran after suspend: %d", tools.CallCount())
	}
	if ch.PostCount() != 1 {
		t.Fatalf("people not told: posts %d", ch.PostCount())
	}
}

func TestSuspendCancelsOpenWaits(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)

	if err := registry.Suspend(ctx, pool, "alert-triage", "sre", audit.Actor{Name: "owner"}, "wrong drafts", false); err != nil {
		t.Fatal(err)
	}
	if n, err := eng.CancelWaits(ctx, "alert-triage", "sre", "owner"); err != nil || n != 1 {
		t.Fatalf("cancel waits: %d %v", n, err)
	}
	if status := waitDone(t, pool, id); status != run.StatusSuspended {
		t.Fatalf("status %q", status)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); !errors.Is(err, run.ErrWaitClosed) {
		t.Fatalf("approve a cancelled wait: %v", err)
	}
	if tools.CallCount() != 0 || ch.PostCount() != 1 {
		t.Fatalf("tool calls %d, posts %d", tools.CallCount(), ch.PostCount())
	}
}

// A pause lets what began finish: an open wait is still answered and the action runs, while a new
// event ends at the filter without the model. A stop of the connection under the pause stops it again.
func TestPauseLetsBegunFinish(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	model := &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}
	eng, tools, ch, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)

	if err := registry.Pause(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "calm down", false); err != nil {
		t.Fatal(err)
	}
	calls := model.CallCount()
	id2, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d-paused", "fp-paused"))
	if status := waitDone(t, pool, id2); status != run.StatusSuspended {
		t.Fatalf("a new event on a pause: %q", status)
	}
	if e := runError(t, pool, id2); !strings.Contains(e, "agent paused") {
		t.Fatalf("error %q", e)
	}
	if model.CallCount() != calls {
		t.Fatalf("the model was asked on a pause: %d", model.CallCount()-calls)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatalf("approve on a pause: %v", err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("the begun run on a pause: %q", status)
	}
	if tools.CallCount() != 1 {
		t.Fatalf("the action did not run on a pause: %d", tools.CallCount())
	}
}

func TestStopUnderPause(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)

	if err := registry.Pause(ctx, pool, "alert-triage", "", audit.Actor{Name: "owner"}, "calm down", false); err != nil {
		t.Fatal(err)
	}
	if err := registry.Suspend(ctx, pool, "alert-triage", "sre", audit.Actor{Name: "owner"}, "wrong drafts", false); err != nil {
		t.Fatal(err)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); !errors.Is(err, run.ErrSuspended) {
		t.Fatalf("approve under a pause and a stop: %v", err)
	}
	if status := waitDone(t, pool, id); status != run.StatusSuspended || tools.CallCount() != 0 {
		t.Fatalf("status %q, tool calls %d", status, tools.CallCount())
	}
}
