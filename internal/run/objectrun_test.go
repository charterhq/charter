package run_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// reviewPackage adds a critic people start over the object: it reads the work, writes notes, and the
// transition waits for it and for notes without a gap.
func reviewPackage() run.Package {
	p := transitionPackage()
	p.Scenarios["critique"] = run.Scenario{Name: "critique", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
		OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
		Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}},
		Object:   &run.ScenarioObject{Label: "Critic", Reads: []string{"work"}, Writes: []string{"notes"}}}
	p.Object.Actions = []run.ObjectAction{{Scenario: "critique", Label: "Critic", Reads: []string{"work"}}}
	p.Object.Transitions[0].Checks = `{{if not .ran.critique}}the critic has not looked{{"\n"}}{{end}}{{if eq .state.notes "gap"}}an open gap{{end}}`
	c := p.Connections["platform"]
	c.Scenarios = append(c.Scenarios, "critique")
	p.Connections["platform"] = c
	return p
}

// A person starts the critic over the object: its input carries only the fields it reads, a change of
// a field it may not write sends it back once, its notes land in the state; the transition checks see
// that it ran.
func TestObjectRun(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", reviewPackage())
	model := &stub.Model{Outputs: []string{
		`{"reply":"x","state_ops":[{"op":"set","field":"trigger","value":"rewritten"}]}`,
		`{"reply":"x","state_ops":[{"op":"set","field":"notes","value":"fine"}]}`,
	}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}}, as("alice")); err != nil {
		t.Fatal(err)
	}
	v := fill(t, eng, obj.ID, 0)

	if len(v.Actions) != 1 || v.Actions[0].Label != "Critic" || v.Actions[0].Ran != 0 || v.Actions[0].Running {
		t.Fatalf("actions %+v", v.Actions)
	}
	if v.Transitions[0].Checks != "" || strings.Join(v.Transitions[0].Problems, "|") != "the critic has not looked" {
		t.Fatalf("transition %+v", v.Transitions[0])
	}
	var notReady *run.NotReadyError
	if _, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice")); !errors.As(err, &notReady) || len(notReady.Problems) != 1 {
		t.Fatalf("checks must hold the transition: %v", err)
	}
	if _, err := eng.StartObjectRun(ctx, obj.ID, "intake", v.Rev, as("alice")); !errors.Is(err, run.ErrNoAction) {
		t.Fatalf("a conversation scenario is not started over the object: %v", err)
	}
	if _, err := eng.StartObjectRun(ctx, obj.ID, "critique", v.Rev-1, as("alice")); !errors.Is(err, run.ErrRevConflict) {
		t.Fatalf("an old revision: %v", err)
	}
	runID, err := eng.StartObjectRun(ctx, obj.ID, "critique", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var members, runs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action = 'object.members'), count(*) FILTER (WHERE action = 'object.run')
		FROM audit_log WHERE target = $1`, obj.ID).Scan(&members, &runs); err != nil || members != 1 || runs != 1 {
		t.Fatalf("the log of the object: %d members, %d runs: %v", members, runs, err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	var in struct {
		Object struct {
			State map[string]any `json:"state"`
		} `json:"object"`
	}
	if err := json.Unmarshal(model.Inputs[0], &in); err != nil || len(in.Object.State) != 1 || in.Object.State["work"] != "triage alerts" {
		t.Fatalf("the input carries only what the scenario reads: %s", model.Inputs[0])
	}
	if model.Calls != 2 {
		t.Fatalf("a field it may not write sends it back once: %d calls", model.Calls)
	}

	snap, _ := eng.GetObject(ctx, obj.ID)
	if snap.State["notes"] != "fine" || snap.State["trigger"] != "a new alert" {
		t.Fatalf("state %v", snap.State)
	}
	if snap.Actions[0].Ran != snap.Rev || snap.Actions[0].Running || snap.Actions[0].Stale || len(snap.Transitions[0].Problems) != 0 {
		t.Fatalf("after the run: actions %+v, problems %v, rev %d", snap.Actions, snap.Transitions[0].Problems, snap.Rev)
	}
	named := false
	for _, e := range events(t, eng, obj.ID) {
		var d struct {
			Scenario string `json:"scenario"`
		}
		_ = json.Unmarshal(e.Data, &d)
		named = named || (e.Type == "run" && d.Scenario == "critique")
	}
	if !named {
		t.Fatalf("run events name the scenario: %v", eventTypes(events(t, eng, obj.ID)))
	}
	after, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"trigger": {Value: json.RawMessage(`"another alert"`), Rev: snap.Rev}}, "alice")
	if err != nil || after.Actions[0].Stale {
		t.Fatalf("a field the critic does not read leaves it fresh: %v %+v", err, after.Actions)
	}
	after, err = eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"triage more"`), Rev: after.Rev}}, "alice")
	if err != nil || !after.Actions[0].Stale {
		t.Fatalf("a field the critic reads makes it stale: %v %+v", err, after.Actions)
	}
	snap = after
	if _, err := eng.StartTransition(ctx, obj.ID, "review", snap.Rev, as("alice")); err != nil {
		t.Fatalf("the checks pass now: %v", err)
	}
}
