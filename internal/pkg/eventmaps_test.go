package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

// withTrigger is the example whose connection takes its tickets by the trigger given.
func withTrigger(t *testing.T, trigger string) fstest.MapFS {
	t.Helper()
	m := example(t)
	const file, was = "connections/support.yml", "tickets: {receiver: raw}"
	src := string(m[file].Data)
	if !strings.Contains(src, was) {
		t.Fatal("the example has another trigger")
	}
	m[file] = &fstest.MapFile{Data: []byte(strings.Replace(src, was, "tickets: "+trigger, 1))}
	return m
}

func TestEventMap(t *testing.T) {
	const input = `subject: {path: $.issue.title}, body: {path: $.issue.text}`
	p, problems := pkg.Load(withTrigger(t, `{receiver: raw, event: {when: [{all: [{path: $.draft, in: [false]}]}], input: {`+eventFields(t)+`}, object_key: [{path: $.id}]}}`))
	if problems != nil {
		t.Fatal(problems)
	}
	raw, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	ev := st.Connections["support"].Triggers["tickets"].Event
	if ev == nil || len(ev.When) != 1 || ev.When[0].All[0].In[0] != false || ev.ObjectKey[0].Path != "$.id" {
		t.Fatalf("compiled map: %+v", ev)
	}

	for trigger, want := range map[string]string{
		`{receiver: alertmanager, event: {input: {` + eventFields(t) + `}}}`:                       "the format alertmanager already reads it",
		`{event: {input: {` + eventFields(t) + `, x: {path: $..y}}}}`:                              ".. is not supported",
		`{event: {input: {x: {path: $.y}}}}`:                                                       "event.input does not fill it",
		`{event: {input: {` + strings.ReplaceAll(eventFields(t), "}", ", optional: true}") + `}}}`: "cannot be optional",
		`{event: {inputs: {` + eventFields(t) + `}}}`:                                              "inputs",
	} {
		if _, problems := pkg.Load(withTrigger(t, trigger)); !strings.Contains(problems.Error(), want) {
			t.Errorf("%s: %v, want %q", trigger, problems, want)
		}
	}
	_ = input
}

// eventFields maps every field the scenario of the example needs.
func eventFields(t *testing.T) string {
	t.Helper()
	p, problems := pkg.Load(example(t))
	if problems != nil {
		t.Fatal(problems)
	}
	var in struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(p.Scenarios["classify"].InputSchema, &in); err != nil || len(in.Required) == 0 {
		t.Fatalf("input of the example: %v %v", in, err)
	}
	var out []string
	for _, f := range in.Required {
		out = append(out, f+": {path: $."+f+"}")
	}
	return strings.Join(out, ", ")
}
