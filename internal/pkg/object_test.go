package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/charterhq/charter/internal/pkg"
)

const objectSchema = `{"type":"object","required":["work"],"properties":{
  "work":{"type":"string","title":"Work","description":"What job does the agent do?"},
  "cases":{"type":"array","minItems":5,"x-charter-collection":true,"items":{"type":"object","properties":{"id":{"type":"string"},"came":{"type":"string"}}}}}}`

// withObject turns the example into an agent with memory: object.
func withObject(m fstest.MapFS) {
	replace(m, "agent.yml", "  memory: none\n", `  memory: object
  object:
    schema: object/schema.json
    opener: object/opener.md.tmpl
    stages:
      - {id: request, title: Request, artifacts: [{kind: brief, title: Brief}]}
      - {id: review, title: Review}
`)
	m["object/schema.json"] = &fstest.MapFile{Data: []byte(objectSchema)}
	m["object/opener.md.tmpl"] = &fstest.MapFile{Data: []byte("{{.Filled}} of {{.Total}}{{range .Missing}}, {{.Title}}{{end}}")}
}

func TestObjectPackage(t *testing.T) {
	m := example(t)
	withObject(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	o := st.Object
	if o == nil || !strings.Contains(o.Schema, `"x-charter-collection":true`) || !strings.HasPrefix(o.Opener, "{{.Filled}}") ||
		len(o.Stages) != 2 || o.Stages[0].Artifacts[0].Title != "Brief" || st.Scenarios["classify"].Memory != "object" {
		t.Fatalf("stored object: %+v", o)
	}
}

func TestObjectProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"object without memory object", func(m fstest.MapFS) {
			withObject(m)
			replace(m, "agent.yml", "  memory: object\n", "  memory: thread\n")
		}, "spec.object is only meaningful with memory: object"},
		{"missing schema", func(m fstest.MapFS) { withObject(m); delete(m, "object/schema.json") }, "object/schema.json: object schema file is missing"},
		{"schema not an object", func(m fstest.MapFS) {
			withObject(m)
			m["object/schema.json"] = &fstest.MapFile{Data: []byte(`{"type":"array"}`)}
		}, "must be of type object"},
		{"collection without id", func(m fstest.MapFS) {
			withObject(m)
			m["object/schema.json"] = &fstest.MapFile{Data: []byte(strings.Replace(objectSchema, `"id":{"type":"string"},`, "", 1))}
		}, "collection items need an id"},
		{"broken opener", func(m fstest.MapFS) {
			withObject(m)
			m["object/opener.md.tmpl"] = &fstest.MapFile{Data: []byte("{{.Filled")}
		}, "opener template does not parse"},
		{"duplicate stage", func(m fstest.MapFS) {
			withObject(m)
			replace(m, "agent.yml", "{id: review, title: Review}", "{id: request, title: Again}")
		}, "duplicate stage"},
		{"message receiver other than web", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "    - {type: event, source: tickets}\n", "    - {type: message, source: tickets}\n")
			replace(m, "connections/support.yml", "tickets: {receiver: raw}", "tickets: {receiver: chat}")
		}, "a message source takes receiver web"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			c.edit(m)
			_, problems := pkg.Load(m)
			if !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want problem containing %q, got:\n%v", c.want, problems)
			}
		})
	}
}

// A message source the core API serves passes validation.
func TestWebMessageSource(t *testing.T) {
	m := example(t)
	replace(m, "scenarios/classify/scenario.yml", "    - {type: event, source: tickets}\n", "    - {type: message, source: tickets}\n")
	replace(m, "connections/support.yml", "tickets: {receiver: raw}", "tickets: {receiver: web}")
	replace(m, "scenarios/classify/input.schema.json", `"required": ["ticket"],`, "")
	if _, problems := pkg.Load(m); problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
}

// withTransition adds a transition from request to review that opens the request with a tool.
func withTransition(m fstest.MapFS) {
	withObject(m)
	replace(m, "agent.yml", "  tools: []\n", "  tools:\n    - {ref: platform, functions: [open_request]}\n")
	replace(m, "agent.yml", "      - {id: review, title: Review}\n", `      - {id: review, title: Review}
    transitions:
      - {from: request, to: review, requires: complete, approvers: [owner], timeout: 168h,
         action: platform.open_request, params: object/open_request.json.tmpl, result_artifacts: .artifacts}
`)
	m["object/open_request.json.tmpl"] = &fstest.MapFile{Data: []byte(`{"object": {{json .id}}, "work": {{json .state.work}}}`)}
}

// A transition compiles to a scenario of its own: no model, the action and its approval, the
// parameters template; the object lists it for the UI.
func TestTransitionPackage(t *testing.T) {
	m := example(t)
	withTransition(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	s, ok := st.Scenarios["@transition/review"]
	if !ok || s.Transition == nil || s.Action != "platform.open_request" || s.Autonomy != "act" || s.Approval == nil ||
		s.Approval.Approvers[0] != "owner" || time.Duration(s.Approval.Timeout) != 168*time.Hour || s.Transition.ResultArtifacts != ".artifacts" ||
		!strings.Contains(s.Transition.Params, "json .state.work") {
		t.Fatalf("transition scenario: %+v %+v", s, s.Transition)
	}
	if tv := st.Object.Transitions; len(tv) != 1 || tv[0].From != "request" || tv[0].To != "review" || tv[0].Requires != "complete" {
		t.Fatalf("object transitions: %+v", tv)
	}
}

// A transition without an action is a move people make: no scenario of its own, nobody confirms it.
func TestTransitionMovePackage(t *testing.T) {
	m := example(t)
	withTransition(m)
	replace(m, "agent.yml", "result_artifacts: .artifacts}\n", "result_artifacts: .artifacts}\n      - {from: review, to: request, label: Fix}\n")
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Scenarios["@transition/request"]; ok {
		t.Fatal("a move has no scenario")
	}
	if tv := st.Object.Transitions; len(tv) != 2 || tv[1].Action != "" || tv[1].Label != "Fix" || len(tv[1].Approvers) != 0 {
		t.Fatalf("object transitions: %+v", tv)
	}
}

func TestTransitionProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"unknown stage", func(m fstest.MapFS) { withTransition(m); replace(m, "agent.yml", "to: review,", "to: nowhere,") }, `to "nowhere" is not a stage`},
		{"undeclared tool", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "action: platform.open_request", "action: jira.create")
		}, `action "jira.create" is not a tool declared in spec.tools`},
		{"function not allowed", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "action: platform.open_request", "action: platform.delete_all")
		}, `function "delete_all" of tool "platform" is not allowed`},
		{"unknown requirement", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "requires: complete", "requires: vibes")
		}, "requires \"vibes\" is unknown"},
		{"unknown role", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "approvers: [owner]", "approvers: [boss]")
		}, `approver "boss" is not a role`},
		{"bad timeout", func(m fstest.MapFS) { withTransition(m); replace(m, "agent.yml", "timeout: 168h", "timeout: a week") }, "is not a duration"},
		{"missing params", func(m fstest.MapFS) { withTransition(m); delete(m, "object/open_request.json.tmpl") }, "transition params template is missing"},
		{"move with params", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "result_artifacts: .artifacts}\n", "result_artifacts: .artifacts}\n      - {from: review, to: request, approvers: [owner]}\n")
		}, "a transition without an action is a move people make"},
		{"broken params", func(m fstest.MapFS) {
			withTransition(m)
			m["object/open_request.json.tmpl"] = &fstest.MapFile{Data: []byte("{{json .id")}
		}, "transition params template does not parse"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			c.edit(m)
			_, problems := pkg.Load(m)
			if !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want problem containing %q, got:\n%v", c.want, problems)
			}
		})
	}
}

// withViews gives the object labels, a short field label and a view.
func withViews(m fstest.MapFS) {
	withObject(m)
	replace(m, "agent.yml", "      - {id: review, title: Review}\n", `      - {id: review, title: Review}
    labels: {frozen: Sent}
    views:
      - {id: package, title: Package, template: object/package.yaml.tmpl}
`)
	m["object/package.yaml.tmpl"] = &fstest.MapFile{Data: []byte("goals:{{with .state.work}} {{.}} #@work{{else}} # empty{{end}}\n")}
	m["object/schema.json"] = &fstest.MapFile{Data: []byte(strings.Replace(objectSchema, `"title":"Work",`, `"title":"Work","x-charter-short":"Job",`, 1))}
}

func TestObjectViews(t *testing.T) {
	m := example(t)
	withViews(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	o := st.Object
	if o.Labels.Frozen != "Sent" || len(o.Views) != 1 || o.Views[0].Title != "Package" ||
		!strings.HasPrefix(o.Views[0].Template, "goals:") {
		t.Fatalf("stored object: %+v", o)
	}
}

func TestViewProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"missing template", func(m fstest.MapFS) { delete(m, "object/package.yaml.tmpl") }, "view template is missing"},
		{"broken template", func(m fstest.MapFS) {
			m["object/package.yaml.tmpl"] = &fstest.MapFile{Data: []byte("{{.state")}
		}, "view template does not parse"},
		{"duplicate view", func(m fstest.MapFS) {
			replace(m, "agent.yml", "template: object/package.yaml.tmpl}\n",
				"template: object/package.yaml.tmpl}\n      - {id: package, title: Again, template: object/package.yaml.tmpl}\n")
		}, "duplicate view"},
		{"no title", func(m fstest.MapFS) { replace(m, "agent.yml", "title: Package, ", "") }, "title is empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			withViews(m)
			c.edit(m)
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
}

// withReview makes the example scenario a critic people start over the object, and the transition
// checks what it left.
func withReview(m fstest.MapFS) {
	withTransition(m)
	replace(m, "agent.yml", "result_artifacts: .artifacts}", "result_artifacts: .artifacts, checks: object/checks.tmpl}")
	m["object/checks.tmpl"] = &fstest.MapFile{Data: []byte(`{{if not .ran.classify}}the critic has not looked{{end}}`)}
	replace(m, "scenarios/classify/scenario.yml", "  level: 1\n",
		"    - {type: object, source: review}\n  object: {label: Critic, reads: [work], writes: [cases]}\n  level: 1\n")
}

func TestObjectScenario(t *testing.T) {
	m := example(t)
	withReview(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	o := st.Object
	if len(o.Actions) != 1 || o.Actions[0].Scenario != "classify" || o.Actions[0].Label != "Critic" ||
		!strings.HasPrefix(o.Transitions[0].Checks, "{{if not .ran.classify}}") {
		t.Fatalf("stored object: %+v", o)
	}
	if so := st.Scenarios["classify"].Object; so == nil || so.Reads[0] != "work" || so.Writes[0] != "cases" {
		t.Fatalf("scenario object: %+v", so)
	}
}

func TestObjectScenarioProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"unknown field", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "writes: [cases]", "writes: [nope]")
		}, `"nope" is not a field of the object state`},
		{"no label", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  object: {label: Critic, reads: [work], writes: [cases]}\n", "")
		}, "a trigger of type object needs spec.object"},
		{"missing checks", func(m fstest.MapFS) { delete(m, "object/checks.tmpl") }, "transition checks template is missing"},
		{"broken checks", func(m fstest.MapFS) {
			m["object/checks.tmpl"] = &fstest.MapFile{Data: []byte("{{if")}
		}, "transition checks template does not parse"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			withReview(m)
			c.edit(m)
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
}

// withEventObject makes the example scenario of an event work on the object its key names (spec 017).
func withEventObject(m fstest.MapFS) {
	withObject(m)
	replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  object: {reads: [work], writes: [cases]}\n  level: 1\n")
}

// A scenario of an event with spec.object loads, keeps its fields and is no action of the object.
func TestEventObjectScenario(t *testing.T) {
	m := example(t)
	withEventObject(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	sc := st.Scenarios["classify"]
	if sc.Object == nil || sc.Object.Writes[0] != "cases" || sc.ObjectAction() {
		t.Fatalf("scenario object: %+v, action %v", sc.Object, sc.ObjectAction())
	}
	if len(st.Object.Actions) != 0 {
		t.Fatalf("actions of the object: %+v", st.Object.Actions)
	}
	for _, s := range pkg.Topology(st, "a", "1.0.0", "d").Scenarios {
		if s.Name == "classify" && s.Kind != "scenario" {
			t.Fatalf("topology kind %q", s.Kind)
		}
	}
}

func TestEventObjectScenarioProblems(t *testing.T) {
	const scn = "scenarios/classify/scenario.yml"
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"label without a trigger of type object", func(m fstest.MapFS) {
			withEventObject(m)
			replace(m, scn, "object: {reads:", "object: {label: Review, reads:")
		}, "label and checks are for a trigger of type object"},
		{"checks without a trigger of type object", func(m fstest.MapFS) {
			withEventObject(m)
			replace(m, scn, "object: {reads:", "object: {checks: object/checks.tmpl, reads:")
		}, "label and checks are for a trigger of type object"},
		{"a message", func(m fstest.MapFS) {
			withEventObject(m)
			replace(m, scn, "    - {type: event, source: tickets}\n", "    - {type: event, source: tickets}\n    - {type: message, source: chat}\n")
		}, "not for a scenario a message or a schedule starts"},
		{"a schedule", func(m fstest.MapFS) {
			withEventObject(m)
			replace(m, scn, "    - {type: event, source: tickets}\n", "    - {type: event, source: tickets}\n    - {type: schedule, source: daily, schedule: \"0 9 * * *\"}\n")
		}, "not for a scenario a message or a schedule starts"},
		{"an agent without memory object", func(m fstest.MapFS) {
			replace(m, scn, "  level: 1\n", "  object: {reads: [work]}\n  level: 1\n")
		}, "spec.object needs memory: object"},
		{"unknown field", func(m fstest.MapFS) {
			withEventObject(m)
			replace(m, scn, "writes: [cases]", "writes: [nope]")
		}, `"nope" is not a field of the object state`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			c.edit(m)
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
}

// A preparation names scenarios over the object; the stored package carries its words and templates.
func TestPrepareOfTransition(t *testing.T) {
	with := func(m fstest.MapFS) {
		withReview(m)
		replace(m, "agent.yml", "checks: object/checks.tmpl}",
			"checks: object/checks.tmpl, prepare: {label: Prepare, steps: [{scenario: classify, label: Checking}], repair: classify, notes: object/notes.tmpl, questions: object/questions.json.tmpl}}")
		m["object/notes.tmpl"] = &fstest.MapFile{Data: []byte(`{{if .state.work}}a note{{end}}`)}
		m["object/questions.json.tmpl"] = &fstest.MapFile{Data: []byte(`[{{if not .state.work}}{"id": "q1", "text": "What work?", "write": {"field": "work"}}{{end}}]`)}
	}
	m := example(t)
	with(m)
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	b, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if pr := st.Object.Transitions[0].Prepare; pr == nil || pr.Label != "Prepare" || pr.Repair != "classify" || len(pr.Steps) != 1 ||
		pr.Steps[0].Label != "Checking" || !strings.Contains(pr.Notes, "a note") || !strings.Contains(pr.Questions, "What work?") {
		t.Fatalf("stored: %+v", pr)
	}
	for name, c := range map[string]struct {
		edit func(m fstest.MapFS)
		want string
	}{
		"unknown step":   {func(m fstest.MapFS) { replace(m, "agent.yml", "{scenario: classify, label", "{scenario: nope, label") }, `"nope" is not a scenario of this agent`},
		"foreign repair": {func(m fstest.MapFS) { replace(m, "agent.yml", "repair: classify", "repair: other") }, `repair "other" is not one of the steps`},
		"once":           {func(m fstest.MapFS) { replace(m, "agent.yml", "label: Checking}", "label: Checking, once: true}") }, "a repair runs again"},
		"no checks":      {func(m fstest.MapFS) { replace(m, "agent.yml", "checks: object/checks.tmpl, prepare", "prepare") }, "prepare needs checks"},
		"no steps": {func(m fstest.MapFS) {
			replace(m, "agent.yml", "steps: [{scenario: classify, label: Checking}], repair: classify", "steps: []")
		}, "prepare needs steps"},
		"no label":          {func(m fstest.MapFS) { replace(m, "agent.yml", "prepare: {label: Prepare, ", "prepare: {") }, "prepare needs a label"},
		"missing notes":     {func(m fstest.MapFS) { delete(m, "object/notes.tmpl") }, "notes template is missing"},
		"broken notes":      {func(m fstest.MapFS) { m["object/notes.tmpl"] = &fstest.MapFile{Data: []byte("{{if")} }, "notes template does not parse"},
		"missing questions": {func(m fstest.MapFS) { delete(m, "object/questions.json.tmpl") }, "questions template is missing"},
		"questions not JSON": {func(m fstest.MapFS) {
			m["object/questions.json.tmpl"] = &fstest.MapFile{Data: []byte(`[{"id": "q1"},]`)}
		}, "questions are not a JSON array"},
		"a question without a place": {func(m fstest.MapFS) {
			m["object/questions.json.tmpl"] = &fstest.MapFile{Data: []byte(`[{"id": "q1", "text": "What work?"}]`)}
		}, "needs id, text and write.field"},
	} {
		t.Run(name, func(t *testing.T) {
			m := example(t)
			with(m)
			c.edit(m)
			if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
}
