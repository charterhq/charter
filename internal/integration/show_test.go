package integration_test

import (
	"encoding/json"
	"testing"

	"github.com/charterhq/charter/internal/integration"
)

// The answer is the one a tracker behind an MCP server gives: text in "result", numbers for ids the arguments name as text.
func TestShow(t *testing.T) {
	w := integration.Show{Args: map[string]any{"issue_key": "{issue_key}", "limit": 5}, Items: "$[*]", Match: "$.id", Title: "$.name"}
	const answer = `{"result":"[{\"id\": 121, \"name\": \"Deleted\"}, {\"id\": 321, \"name\": \"On  hold\\n\"}, {\"id\": 7, \"name\": \"A\"}, {\"id\": \"7\", \"name\": \"B\"}, {\"id\": 8}]"}`
	for value, want := range map[any]string{"321": "On hold", 321.0: "On hold", "5": "", "7": "", "8": "", true: "", "": ""} {
		if got := w.Name(json.RawMessage(answer), value); got != want {
			t.Errorf("%v: %q, want %q", value, got, want)
		}
	}
	for _, broken := range []string{`null`, `{"error":"no such issue"}`, `[{"id":321,"name":5}]`, `text`} {
		if got := w.Name(json.RawMessage(broken), "321"); got != "" {
			t.Errorf("%s: %q", broken, got)
		}
	}
	if b, ok := w.Call(map[string]any{"issue_key": "OPS-1"}); !ok || string(b) != `{"issue_key":"OPS-1","limit":5}` {
		t.Errorf("the call: %s", b)
	}
	if _, ok := w.Call(map[string]any{}); ok {
		t.Error("a call without its argument")
	}
}
