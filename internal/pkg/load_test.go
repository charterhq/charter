package pkg_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
)

func example(t *testing.T) fstest.MapFS {
	t.Helper()
	root := "../../examples/ticket-triage"
	m := fstest.MapFS{}
	err := fsWalk(root, func(rel string, b []byte) { m[rel] = &fstest.MapFile{Data: b} })
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fsWalk(root string, fn func(rel string, b []byte)) error {
	return walk(root, "", fn)
}

func walk(root, rel string, fn func(string, []byte)) error {
	entries, err := os.ReadDir(root + "/" + rel)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := e.Name()
		if rel != "" {
			p = rel + "/" + e.Name()
		}
		if e.IsDir() {
			if err := walk(root, p, fn); err != nil {
				return err
			}
			continue
		}
		b, err := os.ReadFile(root + "/" + p)
		if err != nil {
			return err
		}
		fn(p, b)
	}
	return nil
}

func TestExampleIsValid(t *testing.T) {
	p, problems := pkg.Load(example(t))
	if problems != nil {
		t.Fatalf("example has problems:\n%v", problems)
	}
	if p.Agent.Metadata.Name != "ticket-triage" || len(p.Scenarios) != 1 || len(p.Connections) != 1 {
		t.Fatalf("unexpected package: %+v", p.Agent.Metadata)
	}
	raw, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	c := st.Connections["support"]
	if c.Status != "shadow" || c.Channels["shadow"] != "support-triage-shadow" || c.Triggers["tickets"].Receiver != "raw" {
		t.Fatalf("compiled connection: %+v", c)
	}
	s := st.Scenarios["classify"]
	if s.ModelClass != "fast" || s.Level != 1 || len(s.Triggers) != 1 || len(s.OutputSchema) == 0 || !strings.Contains(s.Instructions, "support triage") {
		t.Fatalf("compiled scenario: %+v", s)
	}
}

// An agent.yml that breaks the format does not hide the mistakes of the scenarios, and what a scenario takes from the
// agent is not called undeclared then.
func TestProblemsOfAgentAndScenarioTogether(t *testing.T) {
	m := example(t)
	replace(m, "agent.yml", "  tools: []\n", "  tools: [tracker.assign_issue]\n")
	replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 3\n  tools: [tracker.get_issue]\n")
	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n")
	p, problems := pkg.Load(m)
	got := problems.Error()
	if p != nil || !strings.Contains(got, "/spec/tools/0") || !strings.Contains(got, "autonomy act needs spec.actions") {
		t.Fatalf("package %v, problems: %s", p, got)
	}
	if strings.Contains(got, "not declared") {
		t.Fatalf("the tools of a broken agent.yml are not known: %s", got)
	}
}

func TestProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"missing card", func(m fstest.MapFS) { delete(m, "agent.yml") }, "agent.yml: file is missing"},
		{"bad api version", func(m fstest.MapFS) { replace(m, "agent.yml", "charter.dev/v1", "charter.dev/v0") }, "/apiVersion"},
		{"missing duties", func(m fstest.MapFS) {
			replace(m, "agent.yml", "  duties:\n    - reads one ticket and returns a category, a queue and a short reason\n", "")
		}, "duties"},
		{"tools on level 1", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 1\n  tools: [jira]\n")
		}, "level 1"},
		{"undeclared tool", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 3\n  tools: [jira]\n")
		}, `tool "jira" is not declared`},
		{"unlisted scenario dir", func(m fstest.MapFS) {
			m["scenarios/extra/scenario.yml"] = &fstest.MapFile{Data: []byte("x")}
		}, "not listed"},
		{"broken output schema", func(m fstest.MapFS) {
			m["scenarios/classify/output.schema.json"] = &fstest.MapFile{Data: []byte(`{"type": 5}`)}
		}, "not a valid JSON Schema"},
		{"no eval cases", func(m fstest.MapFS) { delete(m, "scenarios/classify/eval/cases/refund.yml") }, "no cases"},
		{"connection for other agent", func(m fstest.MapFS) {
			replace(m, "connections/support.yml", "name: ticket-triage", "name: other")
		}, "connection is for agent"},
		{"missing response template", func(m fstest.MapFS) {
			delete(m, "scenarios/classify/response.md.tmpl")
		}, "response template is missing"},
		{"broken response template", func(m fstest.MapFS) {
			m["scenarios/classify/response.md.tmpl"] = &fstest.MapFile{Data: []byte("{{ .output.x | nosuch }}")}
		}, "response template does not parse"},
		{"approval on advise", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  approval: {timeout: 1h}\n")
		}, "approval is only meaningful"},
		{"act without action", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n")
		}, "autonomy act needs spec.actions"},
		{"action on advise", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  actions: [{id: act, title: Do it, function: tracker.add_comment, confirm: none}]\n")
		}, "only meaningful for autonomy act"},
		{"schedule trigger without cron", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "    - {type: event, source: tickets}\n",
				"    - {type: event, source: tickets}\n    - {type: schedule, source: digest}\n")
		}, "type schedule needs a schedule"},
		{"bad cron", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "    - {type: event, source: tickets}\n",
				"    - {type: event, source: tickets}\n    - {type: schedule, source: digest, schedule: \"61 * * * *\"}\n")
		}, `schedule "61 * * * *"`},
		{"connection binds unknown source", func(m fstest.MapFS) {
			replace(m, "connections/support.yml", "    tickets: {receiver: raw}\n", "    tickets: {receiver: raw}\n    mail: {}\n")
		}, `trigger "mail" is not a source`},
		{"schedule on event source", func(m fstest.MapFS) {
			replace(m, "connections/support.yml", "tickets: {receiver: raw}", "tickets: {schedule: \"0 9 * * *\"}")
		}, "only meaningful for schedule sources"},
		{"schedule without the input the schema needs", func(m fstest.MapFS) {
			schedule(m, "")
		}, `trigger "digest": the input of the schedule does not match input_schema of scenario classify: /: missing property 'ticket'`},
		{"schedule with an input the schema refuses", func(m fstest.MapFS) {
			schedule(m, "input: {ticket: 5}")
		}, `trigger "digest": the input of the schedule does not match`},
		{"tool name as identity system", func(m fstest.MapFS) {
			replace(m, "agent.yml", "  tools: []\n", "  tools: []\n  identities:\n    - {system: mattermost, account: bot}\n")
		}, `system "mattermost" is a tool name`},
		{"tool name as trigger source", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "source: tickets}", "source: jira}")
		}, `trigger source "jira" is a tool name`},
		{"bad receiver name", func(m fstest.MapFS) {
			replace(m, "connections/support.yml", "receiver: raw", "receiver: Jira Webhook")
		}, "receiver"},
		{"users on event source", func(m fstest.MapFS) {
			replace(m, "connections/support.yml", "receiver: raw", "receiver: raw, users: [jane]")
		}, "users and channels are only meaningful for message sources"},
		{"the action of before", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n",
				"  autonomy: act\n  action: tracker.add_comment\n  action_input: draft\n  approval: {required: true}\n  action_outcome: done\n")
		}, "spec.actions: actions: [{id: add_comment, title: <what it does>, function: tracker.add_comment, input: draft, confirm: person, outcome: done}]"},
		{"a change on advise", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  changes: [{function: tracker.x, max: 1}]\n")
		}, "spec.changes is only meaningful for autonomy act"},
		{"a change without a limit", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  changes: [{function: tracker.x}]\n")
		}, "max"},
		{"a change twice", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  changes: [{function: tracker.x, max: 1}, {function: tracker.x, max: 2}]\n")
		}, "changes: tracker.x is there twice"},
		{"a change in the list too", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  changes: [{function: tracker.x, max: 1}]\n  actions: [{id: a, title: A, function: tracker.x, confirm: none}]\n")
		}, "changes: tracker.x is in actions too"},
		{"a change by a script", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  changes: [{function: script.x, max: 1}]\n")
		}, "changes: script.x is a package script"},
		{"a step twice", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none}, {id: a, title: B, function: tracker.y, input: queue, confirm: none}")
		}, "actions: a is there twice"},
		{"after a later step", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none, after: [b]}, {id: b, title: B, function: tracker.y, input: queue, confirm: none}")
		}, `action a: after names "b", which is not a step before it`},
		{"a value of a later step", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none, from: {issue_key: b.key}}, {id: b, title: B, function: tracker.y, input: queue, confirm: none}")
		}, `action a: from.issue_key takes "b.key", and "b" is not a step before it`},
		{"a value in a condition", func(m fstest.MapFS) {
			m["scenarios/classify/note.tmpl"] = &fstest.MapFile{Data: []byte("{{ if .steps.a.answer.key }}x{{ end }}")}
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none}, {id: b, title: B, function: tracker.y, input: queue, confirm: none, render: [{field: body, template: note.tmpl}]}")
		}, "action b: render body: .steps.a.answer.key is not known yet"},
		{"a template takes a value of itself", func(m fstest.MapFS) {
			m["scenarios/classify/note.tmpl"] = &fstest.MapFile{Data: []byte("{{ .steps.b.answer.key }}")}
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none}, {id: b, title: B, function: tracker.y, input: queue, confirm: none, render: [{field: body, template: note.tmpl}]}")
		}, "action b: a template takes .steps.b, which is not a step before it"},
		{"two steps with the whole output", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x, input: queue, confirm: none}, {id: b, title: B, function: tracker.y, confirm: none}")
		}, "action b needs input"},
		{"a step that does not say whether it asks", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x}")
		}, "missing property 'confirm'"},
		{"another approver and nothing to approve", func(m fstest.MapFS) {
			acts(m, "{id: a, title: A, function: tracker.x, confirm: none}")
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: act\n", "  autonomy: act\n  approval: {distinct_approver: true}\n")
		}, "approval.distinct_approver needs a step"},
		{"input not in output schema", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  actions: [{id: act, title: Do it, function: tracker.add_comment, confirm: none, input: draft}]\n")
		}, `input "draft" is not a property`},
		{"action with undeclared tool", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  actions: [{id: act, title: Do it, function: wiki.edit, confirm: none}]\n")
		}, "is not declared in agent.yml"},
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

// acts makes the example act with the steps.
func acts(m fstest.MapFS, steps string) {
	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  actions: ["+steps+"]\n")
}

// schedule adds a timetable to the example, bound by its connection with the given keys.
func schedule(m fstest.MapFS, binding string) {
	replace(m, "scenarios/classify/scenario.yml", "    - {type: event, source: tickets}\n",
		"    - {type: event, source: tickets}\n    - {type: schedule, source: digest, schedule: \"0 9 * * *\"}\n")
	replace(m, "connections/support.yml", "    tickets: {receiver: raw}\n", "    tickets: {receiver: raw}\n    digest: {"+binding+"}\n")
}

// A schedule brings the input its connection writes, an empty object without one.
func TestScheduleInput(t *testing.T) {
	filled := example(t)
	schedule(filled, `input: {ticket: {id: "T-1", subject: s, body: b}}`)
	empty := example(t)
	schedule(empty, "")
	replace(empty, "scenarios/classify/input.schema.json", `"required": ["ticket"],`, "")
	for name, m := range map[string]fstest.MapFS{"filled": filled, "empty": empty} {
		if _, problems := pkg.Load(m); problems != nil {
			t.Fatalf("%s: %v", name, problems)
		}
	}
}

// A message brings what the core writes. A schema that asks for a field of its own, or closes itself to these, would
// refuse every message of every person.
func TestMessageInput(t *testing.T) {
	for in, want := range map[string]string{
		`{"type":"object","required":["message"]}`: "",
		`{"type":"object","required":["message"],"properties":{"message":{"type":"object","required":["text"]}}}`:          "",
		`{"type":"object","required":["question"],"properties":{"question":{"type":"string"}}}`:                            "missing property 'question'",
		`{"type":"object","required":["message"],"properties":{"message":{"type":"object"}},"additionalProperties":false}`: "additional properties",
	} {
		m := fstest.MapFS{}
		root := os.DirFS("../../examples/builder/scenarios/intake/eval/packages/release-notes")
		if err := fs.WalkDir(root, ".", func(f string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := fs.ReadFile(root, f)
			m[f] = &fstest.MapFile{Data: b}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		m["scenarios/answer/input.schema.json"] = &fstest.MapFile{Data: []byte(in)}
		m["scenarios/answer/eval/cases/sso.yml"] = &fstest.MapFile{Data: []byte("id: sso\ninput: {message: {text: hello}, question: hello}\nexpected: {version: \"4.2\"}\n")}
		_, problems := pkg.Load(m)
		var got string
		for _, p := range problems {
			if p.File == "connections/support.yml" {
				got += p.Msg
			}
		}
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func replace(m fstest.MapFS, file, old, new string) {
	s := string(m[file].Data)
	if !strings.Contains(s, old) {
		panic(file + ": no " + old)
	}
	m[file] = &fstest.MapFile{Data: []byte(strings.Replace(s, old, new, 1))}
}

// The reference builder loads clean: the names the web UI expects by default.
func TestBuilderExampleIsValid(t *testing.T) {
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatalf("builder example has problems:\n%v", problems)
	}
	if p.Agent.Metadata.Name != "builder" || len(p.Connections) != 1 || len(p.Scenarios) != 6 {
		t.Fatalf("unexpected package: %+v, %d connections, %d scenarios", p.Agent.Metadata, len(p.Connections), len(p.Scenarios))
	}
	raw, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Connections["platform"]; !ok {
		t.Fatal("no platform connection")
	}
	for _, s := range []string{"intake", "understand", "critique", "describe", "conform"} {
		if _, ok := st.Scenarios[s]; !ok {
			t.Fatalf("no scenario %s", s)
		}
	}
	// a draft of the reference builder ends published in this installation, by the built-in action; people
	// move a published one back to fix it
	if st.Object == nil || len(st.Object.Stages) != 2 || len(st.Object.Transitions) != 2 || st.Object.Transitions[0].Action != run.ActionPublish ||
		st.Object.Transitions[1].From != "published" || st.Object.Transitions[1].Action != "" {
		t.Fatalf("object stages %+v transitions %+v", st.Object.Stages, st.Object.Transitions)
	}
}

// A refusal says how to put it right: a text without quotes that YAML read as something else. A name of a system
// for the source of events is told in the same reading, also while agent.yml itself does not fit.
func TestRefusalTellsWhatToDo(t *testing.T) {
	m := example(t)
	replace(m, "agent.yml", "  goals:\n", "  goals:\n    - false\n    - answers sooner: in a minute\n")
	replace(m, "scenarios/classify/scenario.yml", "source: tickets", "source: jira")
	_, problems := pkg.Load(m)
	if problems == nil {
		t.Fatal("no problems")
	}
	for _, want := range []string{"/spec/goals/0: got boolean, want string (put the text in double quotes)",
		"/spec/goals/1: got object, want string (put the text in double quotes)", `trigger source "jira" is a tool name`} {
		if !strings.Contains(problems.Error(), want) {
			t.Errorf("no %q in:\n%v", want, problems)
		}
	}
}
