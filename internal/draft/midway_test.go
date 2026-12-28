package draft

import (
	"encoding/json"
	"strings"
	"testing"
)

// A function the model calls while it works does not become a step of the list when its system is connected.
func TestConnectLeavesMidway(t *testing.T) {
	const scenario = "spec:\n  output_schema: output.schema.json\n  autonomy: act\n  changes:\n    - {function: ops.restart, max: 2}\n"
	files := []File{{Path: AgentFile, Content: "spec:\n  tools:\n    - {ref: ops, functions: [restart]}\n"}, {Path: "scenarios/mend/scenario.yml", Content: scenario},
		{Path: "scenarios/mend/output.schema.json", Content: `{"type":"object","properties":{}}`}}
	out, err := Connect(files, Connection{System: "ops", Scenario: "mend", Changes: []NewChange{{Function: "restart", Arguments: json.RawMessage(`{"type":"object"}`)}, {Function: "note", Arguments: json.RawMessage(`{"type":"object"}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out {
		if f.Path == "scenarios/mend/scenario.yml" && (strings.Contains(f.Content, "id: restart") || !strings.Contains(f.Content, "ops.note")) {
			t.Errorf("the scenario:\n%s", f.Content)
		}
	}
	if m := MidwayChanges(scenario); len(m) != 1 || m[0] != (Midway{Function: "ops.restart", Max: 2}) {
		t.Errorf("midway: %v", m)
	}
}
