package eventmap

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func docs(t *testing.T, bodies ...string) []any {
	t.Helper()
	var out []any
	for _, b := range bodies {
		var v any
		if err := json.Unmarshal([]byte(b), &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func TestMissing(t *testing.T) {
	const body = `{"key":"T-7","fields":{"summary":"secret words","assignee":null,"labels":[],"components":[{"name":"network"}],"project":{"key":"DEMO"},"a b":1},"changes":[{"field":"x"}]}`
	field := func(path string) Spec { return Spec{Input: map[string]Field{"f": {Path: path}}} }
	optional := func(path string) Spec { return Spec{Input: map[string]Field{"f": {Path: path, Optional: true}}} }
	for name, c := range map[string]struct {
		spec Spec
		want string // "" – nothing is wrong
	}{
		"right":                         {field("$.fields.summary"), ""},
		"a level is left out":           {field("$.summary"), "input.f: $.summary is not in the event, it has $.fields.summary"},
		"a level too many":              {field("$.fields.key"), "input.f: $.fields.key is not in the event, it has $.fields.project.key or $.key"},
		"a list below":                  {field("$.components[*].name"), "input.f: $.components[*].name is not in the event, it has $.fields.components[*].name"},
		"inside of a list":              {field("$.field"), "input.f: $.field is not in the event, it has $.changes[*].field"},
		"a name in quotes":              {field(`$["a b"]`), `input.f: $["a b"] is not in the event, it has $.fields["a b"]`},
		"nowhere":                       {field("$.title"), "input.f: $.title is not in the event"},
		"the end of it nowhere":         {field("$.fields.components[*].nme"), "input.f: $.fields.components[*].nme is not in the event"},
		"null":                          {field("$.fields.assignee"), ""},
		"below null":                    {field("$.fields.assignee.name"), ""},
		"of an empty list":              {field("$.fields.labels[*].name"), ""},
		"a filter is not followed":      {field(`$.changes[?@.field == "status"].to`), ""},
		"before a filter":               {field(`$.items[?@.field == "status"].to`), "input.f: "},
		"optional and nowhere":          {optional("$.parent"), ""},
		"optional and in another place": {optional("$.components[*].name"), "input.f: $.components[*].name is not in the event, it has $.fields.components[*].name"},
		"optional, its last name alone": {optional("$.other.summary"), ""},
		"a condition in another place":  {Spec{When: []Group{{All: []Condition{{Path: "$.project.key", In: []any{"DEMO"}}}}}}, "when[0].all[0]: $.project.key is not in the event, it has $.fields.project.key"},
		"a condition nowhere":           {Spec{When: []Group{{All: []Condition{{Path: "$.action", In: []any{"created"}}}}}}, ""},
		"keys":                          {Spec{ObjectKey: []Part{{Path: "$.id"}}, DeliveryID: []Part{{Header: "X-Id"}, {Path: "$.key"}}}, "object_key[0]: $.id is not in the event"},
		"not a path":                    {field("summary"), ""},
	} {
		got := c.spec.Missing(docs(t, body))
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if strings.Contains(strings.Join(got, " "), "secret") {
			t.Errorf("%s tells a value: %q", name, got)
		}
	}
	// one kind of event has it, the latest does not
	if got := field("$.comment.id").Missing(docs(t, body, `{"comment":{"id":1}}`)); len(got) != 0 {
		t.Errorf("in an earlier event: %q", got)
	}
	if got := field("$.x").Missing(nil); got != nil {
		t.Errorf("no event came: %q", got)
	}
	if got := field("$.x").Missing(docs(t, `"text"`)); len(got) != 1 {
		t.Errorf("a body that is no object: %q", got)
	}
}

// A body made to be deep and wide costs a bounded search.
func TestMissingBounded(t *testing.T) {
	deep := strings.Repeat(`{"a":[`, 2000) + "1" + strings.Repeat(`]}`, 2000)
	wide := `{"w":[` + strings.TrimSuffix(strings.Repeat(`{"b":{"c":1}},`, 20000), ",") + `]}`
	s := Spec{Input: map[string]Field{"f": {Path: "$.z"}, "g": {Path: "$.c"}}}
	if got := s.Missing(docs(t, deep, wide)); len(got) != 2 || !slices.ContainsFunc(got, func(x string) bool { return strings.Contains(x, "$.w[*].b.c") }) {
		t.Errorf("%q", got)
	}
}
