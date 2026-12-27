package run_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

func TestEvaluateWithholdsAction(t *testing.T) {
	model := &stub.Model{Outputs: []string{`{"answer": "a", "draft": {"summary": "s"}}`}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := run.Scenario{Name: "intake", Level: 3, ModelClass: "c", Autonomy: "act", Action: "jira.create_issue", ActionInput: "draft",
		Tools: []string{"jira.search", "jira.create_issue"}, OutputSchema: json.RawMessage(`{"type": "object"}`)}
	res, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Actions) != 1 || res.Actions[0].Function != "jira.create_issue" || string(res.Actions[0].Args) != `{"summary": "s"}` {
		t.Fatalf("action: %+v", res)
	}
	if got := model.Tools[0]; !slices.Equal(got, []string{"jira.search"}) {
		t.Fatalf("tools offered: %v", got)
	}
	if scn.Tools[1] != "jira.create_issue" {
		t.Fatal("scenario tools changed")
	}
}

// An evaluation asks the model for the result the way a live run does and gives back what it named,
// with the field out of the output before the check.
func TestEvaluateOutcome(t *testing.T) {
	model := &stub.Model{Outputs: []string{`{"answer":"a","_charter_outcome":"resolved"}`}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := run.Scenario{Name: "s", Level: 3, ModelClass: "c", Autonomy: "advise",
		Outcomes:     []run.Outcome{{ID: "resolved", Label: "Resolved", Polarity: "positive"}},
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"answer":{"type":"string"}}}`)}
	res, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Problem != "" || res.Outcome == nil || *res.Outcome != "resolved" || strings.Contains(string(res.Output), run.OutcomeField) {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(model.Instructions[0], "- resolved: Resolved") || !strings.Contains(string(model.Schemas[0]), run.OutcomeField) {
		t.Fatal("the model was not asked for the result")
	}
}

// A case stands in for the trial: the model of a scenario with @trial gets charter.trial and its answer is
// the one of the case; without one the trial is not offered.
func TestEvaluateTrial(t *testing.T) {
	answer := `{"agent":"crm-digest","integrations":[{"name":"crm","state":"ok","calls":[],"published":{"version":"1.0.0","state":"broken","fails":3,"problems":[{"canary":"list_deals","reason":"missing","path":"/items/[]/amount"}]}}]}`
	model := &stub.Model{Outputs: []string{`{"reply":"ok"}`, `{"reply":"ok"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: run.TrialTool, Args: `{}`}}, nil}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := run.Scenario{Name: "integrate", Level: 2, ModelClass: "c", Autonomy: "advise", Tools: []string{run.BuiltinTrial},
		OutputSchema: json.RawMessage(`{"type": "object"}`)}
	if _, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{Trial: json.RawMessage(answer)}); err != nil {
		t.Fatal(err)
	}
	if len(model.Defs) != 1 || !slices.Contains(model.Defs[0], run.TrialTool) || len(model.ToolResults) == 0 || model.ToolResults[0][0] != answer {
		t.Fatalf("defs %v results %v", model.Defs, model.ToolResults)
	}
	if _, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(model.Defs) != 1 {
		t.Fatalf("the trial without a case answer: %v", model.Defs)
	}
}

// A case of a scenario of an event with spec.object gives the input {object, event} itself; its
// state_ops are checked by what the scenario writes, as in a run (spec 017).
func TestEvaluateEventObject(t *testing.T) {
	model := &stub.Model{Outputs: []string{
		`{"reply":"x","state_ops":[{"op":"set","field":"notes","value":"two gaps"}]}`,
		`{"reply":"x","state_ops":[{"op":"set","field":"work","value":"rewritten"}]}`,
		`{"reply":"x","state_ops":[{"op":"set","field":"work","value":"rewritten"}]}`,
	}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := stagesPackage().Scenarios["review"]
	in := json.RawMessage(`{"object":{"rev":3,"state":{"work":"triage alerts"}},"event":{"issue":"DOC-1"}}`)
	opts := run.EvalOptions{ObjectSchema: json.RawMessage(intakeSchema)}
	res, err := eng.Evaluate(tenant.Background(), "alert-triage", scn, nil, nil, in, opts)
	if err != nil || res.Problem != "" {
		t.Fatalf("a case that writes its field: %+v %v", res, err)
	}
	if string(model.Inputs[0]) != string(in) {
		t.Fatalf("the model sees the input of the case: %s", model.Inputs[0])
	}
	res, err = eng.Evaluate(tenant.Background(), "alert-triage", scn, nil, nil, in, opts)
	if err != nil || !strings.Contains(res.Problem, "may change only") {
		t.Fatalf("a case that writes a field it may not: %+v %v", res, err)
	}
}
