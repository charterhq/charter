package run_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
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
	res, err := eng.Evaluate(context.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Action || string(res.ActionArgs) != `{"summary": "s"}` {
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
	res, err := eng.Evaluate(context.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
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
