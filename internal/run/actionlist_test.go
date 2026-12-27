package run

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A version stored before there was a list reads as a list of one, and a list of one reads the same at the core before.
func TestActionListForms(t *testing.T) {
	stored := `{"name":"s","autonomy":"act","action":"tracker.add_label","action_input":"label","approval":{"timeout":"4h","on_timeout":"cancel"},"action_render":{"text":"t"},"action_outcome":"done"}`
	var old Scenario
	if err := json.Unmarshal([]byte(stored), &old); err != nil {
		t.Fatal(err)
	}
	want := []ActionStep{{ID: SingleAction, Function: "tracker.add_label", Input: "label", Ask: true, Render: map[string]string{"text": "t"}, Outcome: "done"}}
	if got := old.Changes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the stored single action reads as %+v", got)
	}
	if old.Asking() == nil || old.Asking().Timeout != old.Approval.Timeout {
		t.Fatalf("its question: %+v", old.Asking())
	}

	one := Scenario{Name: "s", Autonomy: "act"}
	one.SetActions([]ActionStep{{ID: "label", Title: "Set the label", Function: "tracker.add_label", Input: "label", Ask: true, Render: map[string]string{"text": "t"}, Outcome: "done"}}, old.Approval)
	if one.Action != old.Action || one.ActionInput != old.ActionInput || !reflect.DeepEqual(one.Approval, old.Approval) ||
		!reflect.DeepEqual(one.ActionRender, old.ActionRender) || one.ActionOutcome != old.ActionOutcome {
		t.Fatalf("an earlier core reads another action: %+v", one)
	}
	b, _ := json.Marshal(one)
	var back Scenario
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back.Changes(), one.Actions) {
		t.Fatalf("read back: %v %+v", err, back.Changes())
	}
}

// What an earlier core cannot carry out is a function it does not have, and settings of a question do not make a step
// ask.
func TestActionListMark(t *testing.T) {
	question := &Approval{OnTimeout: "cancel"}
	var s Scenario
	s.Autonomy = "act"
	s.SetActions([]ActionStep{{ID: "a", Function: "tracker.comment"}, {ID: "b", Function: "chat.send", Ask: true}}, question)
	if s.Action != ActionList || s.Approval != nil || len(s.Changes()) != 2 || s.Asking() != question {
		t.Fatalf("two steps: %+v", s)
	}
	s.SetActions([]ActionStep{{ID: "a", Function: "tracker.comment"}}, question)
	if s.Action != "tracker.comment" || s.Approval != nil || s.Changes()[0].Ask {
		t.Fatalf("a step on its own: %+v", s)
	}
	s.SetActions(nil, nil)
	if s.Action != "" || s.Changes() != nil {
		t.Fatalf("no steps: %+v", s)
	}
	for _, a := range []string{ActionPublish, ActionList} {
		if got := (Scenario{Autonomy: "act", Action: a}).Changes(); got != nil {
			t.Fatalf("%s is no change of a system: %+v", a, got)
		}
	}
	if got := (Scenario{Autonomy: "advise", Action: "tracker.comment"}).Changes(); got != nil {
		t.Fatalf("an adviser changes nothing: %+v", got)
	}
}
