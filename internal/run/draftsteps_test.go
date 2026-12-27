package run_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

const scenarioYML = "scenarios/classify/scenario.yml"

// What a person set for a step by hand stays when a model writes the scenario anew. An edit that says otherwise is asked
// about once, and one sent again is their word: the choice is gone.
func TestDraftSteps(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	const list = `  autonomy: act
  actions:
    - {id: label, title: Set the label, function: tracker.label, input: label, confirm: person}
    - {id: tell, title: Tell the team, function: tracker.comment, input: tell, confirm: none, after: [label]}
`
	files := triage(t, "1.0.0", func(p, c string) string {
		switch p {
		case scenarioYML:
			return strings.Replace(c, "  autonomy: advise\n", list, 1)
		case "agent.yml":
			return strings.Replace(c, "  tools: []\n", "  tools: [{ref: tracker, functions: [label, comment]}]\n", 1)
		case "scenarios/classify/output.schema.json":
			return strings.Replace(c, `"properties": {`, `"properties": {"label": {"type": "object"}, "tell": {"type": "object"},`, 1)
		}
		return c
	})
	scenario := ""
	for _, f := range files {
		if f.Path == scenarioYML {
			scenario = f.Content
		}
	}
	upload(t, pool, "alice", "", files)
	whole := func(text string) string {
		b, _ := json.Marshal(map[string]any{"reply": "done", "state_ops": []any{map[string]any{"op": "put", "field": "package", "id": scenarioYML, "value": map[string]string{"path": scenarioYML, "content": text}}}})
		return string(b)
	}
	anew := strings.Replace(scenario, "title: Set the label", "title: Put the label", 1)
	back := editOp(scenarioYML, "input: label, confirm: none", "input: label, confirm: person")
	model := &stub.Model{Outputs: []string{whole(anew), back, editOp(scenarioYML, "Put the label", "Label it"), back, back}}
	eng := startPublisherWith(t, pool, model)
	ctx := tenant.Background()
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	see := func(what string, d run.DraftSteps, want string) {
		t.Helper()
		var out []string
		for _, s := range d.Scenarios {
			for _, x := range s.Steps {
				l := x.ID + " " + x.Title + map[bool]string{true: " asks", false: ""}[x.Asks] + map[bool]string{true: " important", false: ""}[x.Important] + map[bool]string{true: " by hand", false: ""}[x.ByHand]
				out = append(out, l+" "+strings.Join(x.Needs, ","))
			}
		}
		if got := strings.Join(out, "; "); got != want {
			t.Errorf("%s: %s\nwant %s", what, got, want)
		}
	}
	now := func(what, want string) {
		t.Helper()
		d, err := eng.DraftSteps(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		see(what, d, want)
	}
	now("as published", "label Set the label asks ; tell Tell the team label")
	no, yes := false, true
	d, err := eng.SetDraftStep(ctx, id, "classify", "label", draft.StepChoice{Ask: &no}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if d, err = eng.SetDraftStep(ctx, id, "classify", "label", draft.StepChoice{Important: &yes}, "alice"); err != nil {
		t.Fatal(err)
	}
	see("chosen", d, "label Set the label important by hand ; tell Tell the team label")
	if _, err := eng.SetDraftStep(ctx, id, "classify", "nobody", draft.StepChoice{Ask: &no}, "alice"); err != run.ErrNoStep {
		t.Errorf("a step that is not there: %v", err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "build it anew"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	now("written anew", "label Put the label important by hand ; tell Tell the team label")
	var parts string
	if err := pool.QueryRow(ctx, `SELECT parts::text FROM conversation_messages WHERE conversation = $1 AND role = 'agent' ORDER BY seq DESC LIMIT 1`, conv.ID).Scan(&parts); err != nil || !strings.Contains(parts, `"scenarios": ["classify"]`) {
		t.Errorf("the answer does not show the steps: %s %v", parts, err)
	}
	// the first edit is another change with the choice undone by the way: the model hears of it and leaves it
	if status, why := say(t, pool, eng, id, conv.ID, "call it otherwise"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	now("an edit past the choice", "label Label it important by hand ; tell Tell the team label")
	if status, why := say(t, pool, eng, id, conv.ID, "let the label ask me"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	now("the word of the person", "label Label it asks important ; tell Tell the team label")
}
