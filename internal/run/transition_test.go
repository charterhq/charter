package run_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// transitionPackage is the builder package with a transition from request to review: the owner
// confirms, the tool opens the request and reports what it made.
func transitionPackage() run.Package {
	p := builderPackage()
	p.Object.Transitions = []run.TransitionView{{From: "request", To: "review", Requires: "complete", Approvers: []string{"owner"},
		Action: "platform.open_request"}}
	p.Scenarios[run.TransitionPrefix+"review"] = run.Scenario{
		Name: run.TransitionPrefix + "review", Level: 2, Autonomy: "act", Action: "platform.open_request", Memory: "object",
		Approval: &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel", Approvers: []string{"owner"}},
		Transition: &run.Transition{From: "request", To: "review", Requires: "complete", ResultArtifacts: ".artifacts",
			Params: `{"object": {{json .id}}, "team": {{json .attrs.team}}, "work": {{json .state.work}}}`},
	}
	return p
}

func waitEvent(t *testing.T, eng *run.Engine, objID, typ string) run.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range events(t, eng, objID) {
			if e.Type == typ {
				return e
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no %s event: %v", typ, eventTypes(events(t, eng, objID)))
	return run.Event{}
}

func fill(t *testing.T, eng *run.Engine, objID string, rev int64) run.ObjectView {
	t.Helper()
	v, err := eng.EditState(tenant.Background(), objID, map[string]run.FieldEdit{
		"work":    {Value: json.RawMessage(`"triage alerts"`), Rev: rev},
		"trigger": {Value: json.RawMessage(`"a new alert"`), Rev: rev},
		"cases":   {Value: json.RawMessage(`[{"id":"c1","came":"disk"},{"id":"c2","came":"cpu"}]`), Rev: rev},
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A person's command moves the object: the parameters come from the template over the object, the
// owner confirms exactly them, the tool runs once, its artifacts and the new stage are written.
func TestTransition(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", transitionPackage())
	model := &stub.Model{Outputs: []string{`{"reply":"noted","state_ops":[{"op":"set","field":"work","value":"something else"}]}`}}
	eng, tools, _, _ := startEngine(t, pool, model)
	tools.Results = map[string]string{"platform.open_request": `{"artifacts":[
		{"kind":"mr","title":"MR with the brief","system":"gitlab","ref":"!12","url":"https://git.example.com/mr/12"},
		{"kind":"epic","title":"Epic","system":"jira","ref":"AG-1","url":"https://jira.example.com/AG-1"}]}`}
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}, {Person: "bob", Role: "member"}}, as("alice")); err != nil {
		t.Fatal(err)
	}

	var incomplete *run.IncompleteError
	if _, err := eng.StartTransition(ctx, obj.ID, "review", 0, as("alice")); !errors.As(err, &incomplete) || len(incomplete.Missing) != 3 {
		t.Fatalf("an incomplete brief must not move: %v", err)
	}
	v := fill(t, eng, obj.ID, 0)
	if _, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev-1, as("alice")); !errors.Is(err, run.ErrRevConflict) {
		t.Fatalf("an old revision must not move: %v", err)
	}
	if _, err := eng.StartTransition(ctx, obj.ID, "nowhere", v.Rev, as("alice")); !errors.Is(err, run.ErrNoTransition) {
		t.Fatalf("unknown stage: %v", err)
	}
	runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice")); !errors.Is(err, run.ErrTransitionBusy) {
		t.Fatalf("a second command while one is under way: %v", err)
	}

	opened := waitEvent(t, eng, obj.ID, "wait.opened")
	var w run.WaitView
	if err := json.Unmarshal(opened.Data, &w); err != nil {
		t.Fatal(err)
	}
	if w.Tool != "platform.open_request" || w.From != "request" || w.To != "review" || w.Initiator != "alice" ||
		!same(w.Action, `{"object":"`+obj.ID+`","team":"sre","work":"triage alerts"}`) {
		t.Fatalf("wait %+v %s", w, w.Action)
	}
	snap, _ := eng.GetObject(ctx, obj.ID)
	if len(snap.Waits) != 1 || snap.Waits[0].ID != w.ID || snap.Waits[0].To != "review" || !slices.Equal(snap.Waits[0].Approvers, []string{"owner"}) {
		t.Fatalf("snapshot waits %+v", snap.Waits)
	}

	if err := eng.ResolveAsOwner(ctx, w.ID, as("bob"), w.Fingerprint, true, false); !errors.Is(err, run.ErrNotApprover) {
		t.Fatalf("a member is not an approver here: %v", err)
	}
	// a token of bob's account is no more an approver than bob
	if err := eng.ResolveAsToken(ctx, w.ID, run.Approver{Name: "bob-ci", Account: people["bob"]}, w.Fingerprint, true, false); !errors.Is(err, run.ErrNotApprover) {
		t.Fatalf("a token of a member is not an approver here: %v", err)
	}
	if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	if strings.Join(tools.Calls, ",") != "alert-triage/platform.open_request" || !same(json.RawMessage(tools.Args[0]), string(w.Action)) {
		t.Fatalf("tool calls %v %v", tools.Calls, tools.Args)
	}

	got, _ := eng.GetObject(ctx, obj.ID)
	if got.Stage != "review" || len(got.Artifacts) != 2 || got.Artifacts[0].Kind != "mr" || got.Artifacts[0].URL != "https://git.example.com/mr/12" ||
		got.Artifacts[0].Stage != "review" || len(got.Waits) != 0 {
		t.Fatalf("after the transition: stage %s artifacts %+v waits %+v", got.Stage, got.Artifacts, got.Waits)
	}
	types := strings.Join(eventTypes(events(t, eng, obj.ID)), " ")
	for _, want := range []string{"wait.opened", "wait.closed", "artifact", "stage"} {
		if !strings.Contains(types, want) {
			t.Fatalf("no %s in %s", want, types)
		}
	}

	// the state went out with the request: people and the model no longer change it here
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"x"`), Rev: got.Rev}}, "alice"); !errors.Is(err, run.ErrFrozen) {
		t.Fatalf("an edit after the first stage: %v", err)
	}
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	said, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "change the work", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, said); status != run.StatusOK {
		t.Fatalf("a frozen state must not break the answer: %s", status)
	}
	var in run.MessageInput
	_ = json.Unmarshal(model.Inputs[len(model.Inputs)-1], &in)
	after, _ := eng.GetObject(ctx, obj.ID)
	if !in.Object.Frozen || after.Rev != got.Rev || after.State["work"] != "triage alerts" {
		t.Fatalf("frozen=%v rev %d -> %d, work %v", in.Object.Frozen, got.Rev, after.Rev, after.State["work"])
	}
}

// Parameters made of the old state must not be confirmed: any change of the state closes the wait,
// the stage stays.
func TestTransitionSuperseded(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", transitionPackage())
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	v := fill(t, eng, obj.ID, 0)
	runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	opened := waitEvent(t, eng, obj.ID, "wait.opened")
	var w run.WaitView
	_ = json.Unmarshal(opened.Data, &w)

	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"triage and page"`), Rev: v.Rev}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusCancelled {
		t.Fatalf("status %s", status)
	}
	closed := waitEvent(t, eng, obj.ID, "wait.closed")
	var c struct {
		Decision string `json:"decision"`
	}
	_ = json.Unmarshal(closed.Data, &c)
	if c.Decision != "superseded" {
		t.Fatalf("wait closed as %q", c.Decision)
	}
	if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); !errors.Is(err, run.ErrWaitClosed) {
		t.Fatalf("a closed wait must not be answered: %v", err)
	}
	got, _ := eng.GetObject(ctx, obj.ID)
	if got.Stage != "request" || len(tools.Calls) != 0 {
		t.Fatalf("stage %s, calls %v", got.Stage, tools.Calls)
	}
	// people start again on what they see now
	if _, err := eng.StartTransition(ctx, obj.ID, "review", got.Rev, as("alice")); err != nil {
		t.Fatal(err)
	}
}

// A change of the state while somebody answers the wait of a transition: the wait being answered is
// left to the answer – the edit neither waits for it nor writes rejected over it, and the run gets no
// half of a cancelled transition.
func TestSupersedeSkipsWaitBeingAnswered(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", transitionPackage())
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	v := fill(t, eng, obj.ID, 0)
	runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	opened := waitEvent(t, eng, obj.ID, "wait.opened")
	var w run.WaitView
	_ = json.Unmarshal(opened.Data, &w)
	stages := func() int {
		var n int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage'`, runID).Scan(&n)
		return n
	}
	before := stages()

	// the answer holds the wait, as resolve does between taking it and its commit
	answer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Rollback(ctx) }()
	if _, err := answer.Exec(ctx, `UPDATE waits SET state = 'approved', resolved_by = 'alice', resolved_at = now() WHERE id = $1`, w.ID); err != nil {
		t.Fatal(err)
	}
	edited := make(chan error, 1)
	go func() {
		_, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"triage and page"`), Rev: v.Rev}}, "alice")
		edited <- err
	}()
	select {
	case err := <-edited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the edit waits for the wait being answered")
	}
	if err := answer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var state, by string
	_ = pool.QueryRow(ctx, `SELECT state, resolved_by FROM waits WHERE id = $1`, w.ID).Scan(&state, &by)
	if state != "approved" || by != "alice" {
		t.Fatalf("the answer is overwritten: %s by %s", state, by)
	}
	if n := stages(); n != before {
		t.Fatalf("stages of the run %d, were %d", n, before)
	}
}

// A transition without an action is a move people make: the object moves at once, without a run, a
// wait or artifacts, and the stream and the audit say who moved it.
func TestTransitionMove(t *testing.T) {
	pool := newDB(t)
	p := transitionPackage()
	p.Object.Transitions = append(p.Object.Transitions, run.TransitionView{From: "review", To: "request"})
	applyPackage(t, pool, "1.0.0", p)
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{})
	tools.Results = map[string]string{"platform.open_request": `{}`}
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}}, as("alice")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE objects SET stage = 'review' WHERE id = $1`, obj.ID); err != nil {
		t.Fatal(err)
	}
	v, err := eng.GetObject(ctx, obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	runID, err := eng.StartTransition(ctx, obj.ID, "request", v.Rev, as("alice"))
	if err != nil || runID != "" {
		t.Fatalf("move: %q %v", runID, err)
	}
	var stage string
	var runs, audits int
	if err := pool.QueryRow(ctx, `SELECT o.stage, (SELECT count(*) FROM runs WHERE object_id = o.id),
		(SELECT count(*) FROM audit_log WHERE action = 'object.stage' AND target = o.id::text)
		FROM objects o WHERE o.id = $1`, obj.ID).Scan(&stage, &runs, &audits); err != nil {
		t.Fatal(err)
	}
	if stage != "request" || runs != 0 || audits != 1 {
		t.Fatalf("stage %s, runs %d, audit %d", stage, runs, audits)
	}
	e := waitEvent(t, eng, obj.ID, "stage")
	var moved map[string]string
	if json.Unmarshal(e.Data, &moved) != nil || moved["by"] != "alice" || moved["from"] != "review" || moved["to"] != "request" {
		t.Fatalf("stage event %s", e.Data)
	}
}
