package run_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// packageSchema is the intake schema with a field that holds a package: x-charter-check: package.
var packageSchema = strings.Replace(intakeSchema, `"notes":{"type":"string"},`,
	`"notes":{"type":"string"},
  "package":{"type":"array","x-charter-collection":true,"x-charter-check":"package",
    "items":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"path":{"type":"string"},"content":{"type":"string"}}}},`, 1)

func packageFieldPackage() run.Package {
	p := builderPackage()
	p.Object.Schema = packageSchema
	scn := p.Scenarios["intake"]
	scn.OutputSchema = json.RawMessage(`{"type":"object","required":["reply"]}`)
	p.Scenarios["intake"] = scn
	return p
}

// packageItems turns files into items of the package collection.
func packageItems(files []run.PublishFile) []map[string]any {
	out := []map[string]any{}
	for i, f := range files {
		out = append(out, map[string]any{"id": fmt.Sprintf("f%d", i+1), "path": f.Path, "content": f.Content})
	}
	return out
}

var badPackage = `[{"id":"f1","path":"agent.yml","content":"kind: Agent\nmetadata: {name: x}"}]`

// A field marked as a package is checked as a package whenever people or the model write it: a broken
// package is refused, the model gets the problems back; a draft that held a broken package
// before the mark still takes edits of its other fields.
func TestPackageField(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", packageFieldPackage())
	good, _ := json.Marshal(packageItems(exampleFiles(t, "ticket-triage", nil)))
	model := &stub.Model{Outputs: []string{
		`{"reply":"built","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`,
		`{"reply":"built again","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`,
		`{"reply":"built once more","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`,
		`{"reply":"fixed","state_ops":[{"op":"set","field":"work","value":"sort tickets"}]}`,
	}}
	eng := startPublisherWith(t, pool, model)
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "draft", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}

	var invalid *run.InvalidError
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: json.RawMessage(badPackage), Rev: 0}}, "alice"); !errors.As(err, &invalid) ||
		!strings.Contains(strings.Join(invalid.Problems, " "), "package") {
		t.Fatalf("a broken package from a person: %v", err)
	}
	v, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: good, Rev: 0}}, "alice")
	if err != nil {
		t.Fatalf("a package that loads: %v", err)
	}

	// the model writes a broken package three times: its words are kept, the state keeps the good one
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	runID, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "build it", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK || !strings.Contains(runError(t, pool, runID), "package") {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	got, _ := eng.GetObject(ctx, obj.ID)
	if b, _ := json.Marshal(got.State["package"]); !same(b, string(good)) || got.Rev != v.Rev {
		t.Fatalf("a refused package changed the state: rev %d", got.Rev)
	}

	// a draft that held a broken package before the check still takes edits of other fields
	if _, err := pool.Exec(ctx, `UPDATE objects SET state = jsonb_set(state, '{package}', $2::jsonb) WHERE id = $1`, obj.ID, badPackage); err != nil {
		t.Fatal(err)
	}
	got, _ = eng.GetObject(ctx, obj.ID)
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"notes": {Value: json.RawMessage(`"later"`), Rev: got.Rev}}, "alice"); err != nil {
		t.Fatalf("an edit of another field of an old draft: %v", err)
	}

	// evaluation applies the state_ops of a case as a run does
	scn := packageFieldPackage().Scenarios["intake"]
	scn.Object = &run.ScenarioObject{Writes: []string{"package"}}
	model.Outputs = append(model.Outputs,
		`{"reply":"x","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`,
		`{"reply":"x","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`,
		`{"reply":"x","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"agent.yml","content":"kind: Agent"}}]}`)
	res, err := eng.Evaluate(ctx, "alert-triage", scn, nil, nil, json.RawMessage(`{"object":{"state":{}}}`),
		run.EvalOptions{ObjectSchema: json.RawMessage(packageSchema)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempts != 3 || !strings.Contains(res.Problem, "state after state_ops: package:") {
		t.Fatalf("a case with a broken package: %+v", res)
	}
	// operations that do not parse fail the case, as they make a run invalid
	model.Outputs = append(model.Outputs, `{"reply":"x","state_ops":"put the package"}`, `{"reply":"x","state_ops":"put the package"}`, `{"reply":"x","state_ops":"put the package"}`)
	res, err = eng.Evaluate(ctx, "alert-triage", scn, nil, nil, json.RawMessage(`{"object":{"state":{}}}`),
		run.EvalOptions{ObjectSchema: json.RawMessage(packageSchema)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Problem, "state_ops:") {
		t.Fatalf("a case with operations that do not parse: %+v", res)
	}
}

// A package that names an agent of someone else is refused when it is written, before anyone asks
// to publish it: the creator of the object learns the name is taken (not whose) and picks another.
func TestPackageFieldNameTaken(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", packageFieldPackage())
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: "ticket-triage", Team: "t", OwnerID: people["alice"]},
		"1.0.0", "x", json.RawMessage(`{"scenarios":{}}`)); err != nil {
		t.Fatal(err)
	}
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	taken, _ := json.Marshal(packageItems(exampleFiles(t, "ticket-triage", nil)))
	for who, want := range map[string]string{"bob": "name_taken", "alice": ""} {
		obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "draft", nil, as(who))
		if err != nil {
			t.Fatal(err)
		}
		_, err = eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: taken, Rev: 0}}, who)
		var invalid *run.InvalidError
		switch {
		case want == "" && err != nil:
			t.Fatalf("%s writes a package of her own agent: %v", who, err)
		case want != "" && (!errors.As(err, &invalid) || !strings.Contains(strings.Join(invalid.Problems, " "), want) ||
			strings.Contains(strings.Join(invalid.Problems, " "), "alice")):
			t.Fatalf("%s writes a package under the name of alice's agent: %v", who, err)
		}
	}
}

// A system written into a field marked for it is read at once: the model gets what is wrong and mends it, the notes
// beside it are not read. No publisher is needed for that.
func TestSystemsField(t *testing.T) {
	const good = `title: CRM\nauth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: \"{key}\"}]}\ncheck: {function: me, expect: \"$.id\"}\nfunctions:\n  me: {title: Me, description: \"By its id: the person\", effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /me}}\n`
	put := func(content string) string {
		return `{"reply":"written","state_ops":[{"op":"put","field":"package","id":"f1","value":{"path":"systems/crm.yml","content":"` + content + `"}},` +
			`{"op":"put","field":"package","id":"f2","value":{"path":"integrations/crm/evidence.md","content":"a: b: c"}}]}`
	}
	p := packageFieldPackage()
	p.Object.Schema = strings.Replace(p.Object.Schema, `"x-charter-check":"package"`, `"x-charter-check":"systems"`, 1)
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Outputs: []string{put(strings.Replace(good, `\"By its id: the person\"`, `By its id: the person`, 1)), put(good)}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "draft", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var invalid *run.InvalidError
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: json.RawMessage(`[{"id":"f1","path":"systems/crm.yml","content":"title: CRM"}]`)}}, "alice"); !errors.As(err, &invalid) ||
		!strings.Contains(strings.Join(invalid.Problems, " "), "package: systems/crm.yml: ") {
		t.Fatalf("a person writes half a system: %v", err)
	}
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	runID, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "describe the crm", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("%s %s", status, runError(t, pool, runID))
	}
	v, err := eng.GetObject(ctx, obj.ID)
	if b, _ := json.Marshal(v.State["package"]); err != nil || !strings.Contains(string(b), "By its id: the person") {
		t.Fatalf("%v %s", err, b)
	}
}
