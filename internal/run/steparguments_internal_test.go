package run

import (
	"encoding/json"
	"testing"

	"github.com/charterhq/charter/internal/draft"
)

func TestWrongArguments(t *testing.T) {
	shape := func(s string) (a argumentShape) {
		if err := json.Unmarshal([]byte(s), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	comment := shape(`{"properties":{"issue_key":{"type":"string"},"body":{"type":"string"}},"required":["issue_key","body"]}`)
	for name, c := range map[string]struct {
		step   draft.Step
		result string
		want   string
	}{
		"right":         {draft.Step{Input: "c"}, `{"issue_key":{"type":"string"},"body":{"type":"string"}}`, ""},
		"another name":  {draft.Step{Input: "c"}, `{"issue_key":{"type":"string"},"text":{"type":"string"}}`, "tracker.add_comment: it does not get body; it has no argument text"},
		"another type":  {draft.Step{Input: "c"}, `{"issue_key":{"type":"string"},"body":{"type":"array"}}`, "tracker.add_comment: body is string, not array"},
		"of a step":     {draft.Step{Input: "c", From: map[string]string{"issue_key": "create.key"}}, `{"body":{"type":"string"}}`, ""},
		"of a template": {draft.Step{Input: "c", Drawn: []string{"body"}}, `{"issue_key":{"type":"string"}}`, ""},
		"one more":      {draft.Step{Input: "c"}, `{"issue_key":{"type":"string"},"body":{"type":"string"},"note":{"type":"string"}}`, "tracker.add_comment: it has no argument note"},
	} {
		c.step.Function = "tracker.add_comment"
		if got := wrongArguments(c.step, shape(`{"properties":{"c":{"properties":`+c.result+`}}}`), comment); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	open := comment
	open.Additional = json.RawMessage("true")
	if got := wrongArguments(draft.Step{Function: "tracker.add_comment"}, shape(`{"properties":{"issue_key":{},"body":{},"note":{}}}`), open); got != "" {
		t.Errorf("a schema that takes any: %q", got)
	}
}
