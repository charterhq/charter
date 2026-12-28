package run_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// aged rewrites a file of the published version, as if an earlier release had published it: this core would not.
func aged(t *testing.T, pool *pgxpool.Pool, path, from, to string) {
	t.Helper()
	tag, err := pool.Exec(tenant.Background(), `UPDATE agent_version_files SET content = convert_to(replace(convert_from(content, 'UTF8'), $2, $3), 'UTF8')
		WHERE path = $1 AND position($2 in convert_from(content, 'UTF8')) > 0`, path, from, to)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: %v %v", path, tag, err)
	}
}

const scenarioFile = "scenarios/classify/scenario.yml"

// An agent published before spec.actions is changed by one phrase, as any other: nobody is told of forms, the version that
// comes out has the list, and its one step is what the action was.
func TestDraftOfAnOldForm(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "", triage(t, "1.0.0", func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "tools: []", "tools: [{ref: tracker, functions: [add_comment]}]", 1)
		}
		return c
	}))
	aged(t, pool, scenarioFile, "  autonomy: advise\n", "  autonomy: act\n  action: tracker.add_comment\n  approval: {required: true, timeout: 4h}\n")
	was := "description: "
	eng := startPublisherWith(t, pool, &stub.Model{Outputs: []string{editOp("agent.yml", was, was+"quickly ")}})
	ctx := tenant.Background()
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "be quick"); status != run.StatusOK || why != "" {
		t.Fatalf("%s: %s", status, why)
	}
	if d, err := eng.GetAgentDraft(ctx, id); err != nil || len(d.Problems) != 0 || len(d.Files) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	w, runID, code := ask(t, eng, id)
	if code != "" {
		t.Fatal(code)
	}
	if status, why := confirm(t, pool, eng, w, runID); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	version, files := currentFiles(t, pool, "ticket-triage")
	if version != "1.0.1" || !strings.Contains(files[scenarioFile], "actions: [{id: add_comment,") || !strings.Contains(files[scenarioFile], "confirm: person") || strings.Contains(files[scenarioFile], "action: ") {
		t.Errorf("%s:\n%s", version, files[scenarioFile])
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT package -> 'scenarios' -> 'classify' FROM agent_versions WHERE agent = 'ticket-triage' AND version = '1.0.1'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var s run.Scenario
	if err := json.Unmarshal(stored, &s); err != nil || len(s.Changes()) != 1 || s.Changes()[0].Function != "tracker.add_comment" || !s.Changes()[0].Ask || s.Asking() == nil || s.Asking().Timeout == 0 {
		t.Errorf("the step: %+v %+v %v", s.Changes(), s.Asking(), err)
	}
}

// What a later release checks more strictly keeps an agent from being published, and not from being changed: a change is
// refused for what it breaks itself.
func TestDraftWithProblemsOfBefore(t *testing.T) {
	pool := newDB(t)
	p := writerPackage()
	in := p.Scenarios["intake"]
	in.Starts = []run.Start{{Scenario: run.PrepareAction, Label: "Prepare"}}
	p.Scenarios["intake"] = in
	applyPackage(t, pool, "1.0.0", p)
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	aged(t, pool, "connections/support.yml", "scenarios: [classify]", "scenarios: [classify]\n  # of before\n  triggers_of_old: {}")
	was := "description: "
	broken := editOp(scenarioFile, "output_schema: output.schema.json", "output_schema: nowhere.json")
	model := &stub.Model{Outputs: []string{editOp("agent.yml", was, was+"quickly "), broken, broken, broken,
		editOp("connections/support.yml", "  triggers_of_old: {}\n", "")}}
	for i, o := range model.Outputs {
		model.Outputs[i] = strings.Replace(o, "{", `{"_charter_start":[],`, 1)
	}
	eng := startPublisherWith(t, pool, model)
	ctx := tenant.Background()
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "be quick"); status != run.StatusOK || why != "" {
		t.Fatalf("a change that breaks nothing: %s: %s", status, why)
	}
	if in := string(model.InputAt(0)); !strings.Contains(in, "published before it was checked") || !strings.Contains(in, "triggers_of_old") {
		t.Errorf("the one who changes it does not hear of it before: %s", in)
	}
	d, err := eng.GetAgentDraft(ctx, id)
	if err != nil || len(d.Files) != 1 || !slices.ContainsFunc(d.Problems, func(p string) bool { return strings.Contains(p, "triggers_of_old") }) {
		t.Fatalf("people see what is left to mend: %+v %v", d, err)
	}
	if _, _, code := ask(t, eng, id); code == "" {
		t.Error("published with a problem")
	}
	if _, why := say(t, pool, eng, id, conv.ID, "break it"); !strings.Contains(why, "nowhere.json") || strings.Contains(why, "triggers_of_old") {
		t.Errorf("a change that breaks the package: %s", why)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "mend it"); status != run.StatusOK || why != "" {
		t.Fatalf("%s: %s", status, why)
	}
	if d, err := eng.GetAgentDraft(ctx, id); err != nil || len(d.Problems) != 0 {
		t.Errorf("mended: %+v %v", d, err)
	}
}
