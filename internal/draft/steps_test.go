package draft

import (
	"strings"
	"testing"
)

func TestSetStep(t *testing.T) {
	const content = `spec:
  actions:
    - {id: create, title: Create the issue, function: tracker.create, input: a, confirm: person}   # the first
    - id: tell
      title: Tell the team
      function: chat.send
      input: b
      confirm: none
      important: true
      from: {to: create.key}
      render: [{field: text, template: note.tmpl}]
  level: 1
`
	yes, no := true, false
	got, err := SetStep(content, "create", StepChoice{Ask: &no, Important: &yes})
	if err != nil || !strings.Contains(got, "confirm: none, important: true}   # the first\n") {
		t.Fatalf("%v\n%s", err, got)
	}
	if got, err = SetStep(got, "tell", StepChoice{Ask: &yes, Important: &no}); err != nil || !strings.Contains(got, "      confirm: person\n      important: false\n      from:") {
		t.Fatalf("%v\n%s", err, got)
	}
	s := Steps(got)
	if len(s) != 2 || s[0].Ask || !s[0].Important || !s[1].Ask || s[1].Important || s[1].From["to"] != "create.key" || s[1].Templates[0] != "note.tmpl" {
		t.Errorf("%+v", s)
	}
	if same, err := SetStep(got, "tell", StepChoice{Ask: &yes}); err != nil || same != got {
		t.Error("the same choice changes the file")
	}
	if _, err := SetStep(got, "nobody", StepChoice{Ask: &yes}); err == nil {
		t.Error("a step that is not there")
	}
	for p, want := range map[string]string{"scenarios/sort/scenario.yml": "sort", "scenarios/scenario.yml": "", "x/scenarios/sort/scenario.yml": "", "scenarios/a/b/scenario.yml": ""} {
		if name, ok := ScenarioOf(p); ok != (want != "") || ok && name != want {
			t.Errorf("%s: %q %v", p, name, ok)
		}
	}
}
