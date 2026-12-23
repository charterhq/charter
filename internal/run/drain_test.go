package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// gate is a place a test holds work at: it says when the work came and lets it go on.
type gate struct {
	in, out chan struct{}
	cut     atomic.Bool // the work came out because its context ended
}

func newGate() *gate { return &gate{in: make(chan struct{}, 10), out: make(chan struct{})} }

func (g *gate) wait(ctx context.Context) error {
	g.in <- struct{}{}
	select {
	case <-g.out:
		return nil
	case <-ctx.Done():
		g.cut.Store(true)
		return ctx.Err()
	}
}

func (g *gate) came(t *testing.T) {
	t.Helper()
	select {
	case <-g.in:
	case <-time.After(20 * time.Second):
		t.Fatal("the work did not come")
	}
}

type gatedModel struct {
	*stub.Model
	g     *gate
	usage driver.Usage
}

// Run makes its scripted calls first, then waits: a turn that is long after what it did.
func (m gatedModel) Run(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
	res, err := m.Model.Run(ctx, req)
	if werr := m.g.wait(ctx); werr != nil {
		return driver.StepResult{Usage: m.usage}, werr
	}
	return res, err
}

type gatedTools struct {
	*stub.Tools
	g *gate
}

func (t gatedTools) Call(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	res, err := t.Tools.Call(ctx, s, tool, args)
	if werr := t.g.wait(ctx); werr != nil {
		return nil, werr
	}
	return res, err
}

type gatedChannel struct {
	*stub.Channel
	g *gate
}

func (c gatedChannel) Post(ctx context.Context, m driver.Message) (driver.MessageRef, error) {
	ref, err := c.Channel.Post(ctx, m)
	if werr := c.g.wait(ctx); werr != nil {
		return driver.MessageRef{}, werr
	}
	return ref, err
}

func engineOf(t *testing.T, pool *pgxpool.Pool, drv driver.Set) *run.Engine {
	t.Helper()
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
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

// drain stops an engine: at once gives what it does away; the channel gets how it ended.
func drain(eng *run.Engine, atOnce bool) <-chan error {
	soft, expire := context.WithCancel(context.Background())
	if atOnce {
		expire()
	}
	ended := make(chan error, 1)
	go func() {
		defer expire()
		ctx, cancel := context.WithTimeout(tenant.Background(), 30*time.Second)
		defer cancel()
		ended <- eng.Drain(ctx, soft)
	}()
	return ended
}

func drained(t *testing.T, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the engine does not stop")
	}
}

func modelRows(t *testing.T, pool *pgxpool.Pool, id string) (out []string) {
	t.Helper()
	for _, r := range stages(t, pool, id) {
		if r.State == "model" {
			out = append(out, r.String())
		}
	}
	return out
}

// A core that stops ends the step it began and takes no other: the next core goes on, the model is asked once.
func TestDrainEndsWhatItBegan(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	drv, _, _, _ := stub.Set(model)
	drv.Model = gatedModel{Model: model, g: g}
	old := engineOf(t, pool, drv)
	id, _, _ := old.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	ended := drain(old, false)

	next := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	eng, _, _, _ := startEngine(t, pool, next)
	fresh, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	if status := waitDone(t, pool, fresh); status != run.StatusOK {
		t.Fatalf("the new run while the old core ends its own: %q", status)
	}
	if old.Running() != 1 {
		t.Fatalf("the old core does %d jobs", old.Running())
	}
	close(g.out)
	drained(t, ended)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 1 || next.CallCount() != 1 {
		t.Fatalf("the model was asked %d and %d times", model.CallCount(), next.CallCount())
	}
	if g.cut.Load() {
		t.Fatal("the step was cut")
	}
}

// When the time is over the step goes to another core: at once, without an attempt of the queue, with the whole
// budget of calls, and the journal says why.
func TestHandover(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	drv, _, _, _ := stub.Set(model)
	drv.Model = gatedModel{Model: model, g: g, usage: driver.Usage{InputTokens: 10, ModelCalls: 3, ToolCalls: 2}}
	old := engineOf(t, pool, drv)
	id, _, _ := old.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	drained(t, drain(old, true))
	var state string
	var attempt, errs int
	if err := pool.QueryRow(ctx, `SELECT state::text, attempt, coalesce(array_length(errors, 1), 0) FROM river_job
		WHERE kind = 'charter_run_step' AND args ->> 'run_id' = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&state, &attempt, &errs); err != nil {
		t.Fatal(err)
	}
	if state != "available" || attempt != 0 || errs != 0 {
		t.Fatalf("the job is %s after %d attempts and %d errors", state, attempt, errs)
	}

	next := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	startEngine(t, pool, next)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if next.Spent[0] != 0 || next.SpentSteps[0] != 0 {
		t.Fatalf("the handed attempt took %d tool and %d model calls from the run", next.Spent[0], next.SpentSteps[0])
	}
	if n := count(t, pool, `SELECT model_calls FROM runs WHERE id = $1`, id); n < 3 {
		t.Fatalf("the calls of the handed attempt are not paid for: %d", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.handed_over' AND data ->> 'state' = 'model'`, id); n != 1 {
		t.Fatalf("%d events of the handover", n)
	}
	rows := modelRows(t, pool, id)
	if len(rows) != 2 || rows[0] != "model/interrupted/-" || rows[1] != "model/ok/validating" {
		t.Fatalf("stages %v", rows)
	}
	if n := count(t, pool, `SELECT max(attempt) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = 'model'`, id); n != 2 {
		t.Fatalf("the journal counts %d attempts", n)
	}
}

// An action that is on its way ends where it began, whatever time is left: one call, its outcome known.
func TestHandoverLeavesTheActionWhole(t *testing.T) {
	pool := newDB(t)
	scn := act
	scn.Approval = nil
	applyAgent(t, pool, scn)
	ctx, g := tenant.Background(), newGate()
	drv, tools, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full on db01"}`}})
	drv.Tools = gatedTools{Tools: tools, g: g}
	old := engineOf(t, pool, drv)
	id, _, _ := old.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	ended := drain(old, true)
	time.Sleep(300 * time.Millisecond)
	close(g.out)
	drained(t, ended)
	_, again, _, _ := startEngine(t, pool, &stub.Model{})
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if tools.CallCount() != 1 || again.CallCount() != 0 || g.cut.Load() {
		t.Fatalf("called %d and %d times, cut %v", tools.CallCount(), again.CallCount(), g.cut.Load())
	}
}

// Cut before the step began – while the run was read – the job goes back as well, on its last attempt too.
func TestHandoverBeforeTheStep(t *testing.T) {
	pool, owner := testdb.NewOwned(t)
	applyAgent(t, pool, advise)
	ctx := tenant.Background()
	drv, _, _, _ := stub.Set(&stub.Model{})
	idle, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := idle.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	exec(t, pool, `UPDATE river_job SET attempt = max_attempts - 1 WHERE kind = 'charter_run_step'`)
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE agent_versions IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	eng := engineOf(t, pool, drv)
	waitFor(t, "the step stands", func() bool {
		return count(t, pool, `SELECT count(*) FROM river_job WHERE args ->> 'run_id' = $1 AND kind = 'charter_run_step' AND state = 'running'`, id) == 1
	})
	drained(t, drain(eng, true))
	_ = tx.Rollback(ctx)
	if n := count(t, pool, `SELECT count(*) FROM river_job WHERE args ->> 'run_id' = $1 AND state = 'available' AND attempt = max_attempts - 1`, id); n != 1 {
		t.Fatal("the run has no job any more")
	}
	startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
}

// A message is posted and remembered whole: the other core does not post it again.
func TestHandoverPostsOnce(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Channels = map[string]driver.Channel{"chat": gatedChannel{Channel: ch, g: g}}
	old := engineOf(t, pool, drv)
	id, _, _ := old.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	ended := drain(old, true)
	time.Sleep(300 * time.Millisecond)
	close(g.out)
	drained(t, ended)
	_, _, again, _ := startEngine(t, pool, &stub.Model{})
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if ch.PostCount() != 1 || again.PostCount() != 0 {
		t.Fatalf("posted %d and %d times", ch.PostCount(), again.PostCount())
	}
}

// A change made in the loop of the model is not made again: after a handover, and after a core that died with the
// step it took over – the queue then gives a number the journal has already seen, or the same one again.
func TestChangeOnceAfterHandoverAndCrash(t *testing.T) {
	for _, attempt := range []int{0, 1} {
		t.Run(fmt.Sprintf("queue at %d", attempt), func(t *testing.T) { changeOnce(t, attempt) })
	}
}

func changeOnce(t *testing.T, attempt int) {
	t.Helper()
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue", "jira.get_issue"}
	applyAgent(t, pool, scn)
	ctx := tenant.Background()
	registry := jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n")
	first, second := stub.ToolCall{Tool: "jira.create_issue", Args: `{"s":"one"}`}, stub.ToolCall{Tool: "jira.create_issue", Args: `{"s":"two"}`}
	core := func(pool *pgxpool.Pool, g *gate, calls ...stub.ToolCall) (*run.Engine, *stub.Model) {
		model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{calls}}
		drv, _, _, _ := stub.Set(model)
		if drv.Model = model; g != nil {
			drv.Model = gatedModel{Model: model, g: g}
		}
		guard := guardOver(t, pool, registry)
		drv.Tools = guard
		eng := engineOf(t, pool, drv)
		guard.SetEvents(eng)
		return eng, model
	}
	g1 := newGate()
	one, _ := core(pool, g1, first)
	id, _, _ := one.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g1.came(t)
	drained(t, drain(one, true))

	// the second core repeats the first change, makes another and dies: the row of its stage stays open
	mortal, err := pgxpool.NewWithConfig(ctx, pool.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	g2 := newGate()
	two, _ := core(mortal, g2, first, second)
	g2.came(t)
	mortal.Close()
	_ = two.StopAndCancel(ctx)
	if n := count(t, pool, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND status = 'running' AND state = 'model' AND attempt = 2`, id); n != 1 {
		t.Fatalf("%d open stages left by the core that died", n)
	}
	// the number of the queue comes again: for a release that knows no other the calls must not look like its own
	if n := count(t, pool, `SELECT count(*) FROM tool_calls_started WHERE run_id = $1 AND attempt >= 0`, id); n != 0 {
		t.Fatalf("%d calls an earlier release takes for its own", n)
	}
	exec(t, pool, `UPDATE river_job SET state = 'available', scheduled_at = now(), finalized_at = NULL, attempt = $2 WHERE kind = 'charter_run_step' AND args ->> 'run_id' = $1 AND state <> 'completed'`, id, attempt)

	_, last := core(pool, nil, first, second)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if n := jira.Count("create_issue"); n != 2 {
		t.Fatalf("two changes were made %d times: %v", n, last.ToolResults)
	}
}

// People stop an agent while the old core still does its step: it is cut soon, and nobody takes it up.
func TestStopReachesACoreThatDrains(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	drv, _, _, _ := stub.Set(model)
	drv.Model = gatedModel{Model: model, g: g}
	old := engineOf(t, pool, drv)
	id, _, _ := old.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	ended := drain(old, false)
	next := &stub.Model{}
	eng, _, _, _ := startEngine(t, pool, next)
	time.Sleep(200 * time.Millisecond)
	began := time.Now()
	if n, err := eng.CancelRunning(ctx, "alert-triage", "", audit.System("pat"), "enough"); err != nil || n != 1 {
		t.Fatalf("cut %d: %v", n, err)
	}
	drained(t, ended)
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the stop took %s", took)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled || next.CallCount() != 0 {
		t.Fatalf("status %q, the model asked again %d times", status, next.CallCount())
	}
}

// Every core hears a message of a chat: the refusal of one is told once.
func TestRefusalToldOnce(t *testing.T) {
	pool := newDB(t)
	scn := withTriggers(advise, run.Trigger{Type: "message", Source: "chat"})
	applyPackage(t, pool, "1.0.0", run.Package{Scenarios: map[string]run.Scenario{"triage": scn}, Connections: map[string]run.Connection{
		"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive, Triggers: map[string]run.ConnectionTrigger{"chat": {Users: []string{"alice"}}}}}})
	one, _, _, _ := startEngine(t, pool, &stub.Model{})
	two, _, _, _ := startEngine(t, pool, &stub.Model{})
	told := 0
	for _, eng := range []*run.Engine{one, two} {
		_, dup, err := eng.Converse(tenant.Background(), driver.Incoming{Agent: "alert-triage", Connection: "sre", Source: "chat", Conversation: "c", MessageID: "m1", Author: "mallory", Text: "hi"})
		if !errors.Is(err, driver.ErrForbidden) {
			t.Fatalf("err %v", err)
		}
		if !dup {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("told %d times", told)
	}
}
