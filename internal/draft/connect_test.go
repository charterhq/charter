package draft

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/schema"
)

const (
	agentYML    = "# the agent\nspec:\n  persona: persona.md # who\n  tools: []\n  memory: none\n"
	scenarioYML = "spec:\n  triggers:\n    - {type: event, source: tickets}\n  level: 1 # one call\n  output_schema: output.schema.json\n  autonomy: advise\n  eval: eval/\n"
	outputJSON  = "{\n  \"type\": \"object\",\n  \"additionalProperties\": false,\n  \"required\": [\"reason\"],\n  \"properties\": {\n    \"reason\": {\"type\": \"string\"}\n  }\n}\n"
	assignArgs  = `{"$schema":"x","type":"object","required":["issue","who"],"properties":{"issue":{"type":"string"},"who":{"$ref":"#/$defs/person"}},"$defs":{"person":{"type":"string"}}}`
)

func pack(agent, scenario, output string) []File {
	return []File{{Path: AgentFile, Content: agent}, {Path: ScenarioFile("triage"), Content: scenario},
		{Path: "scenarios/triage/output.schema.json", Content: output}, {Path: "persona.md", Content: "Calm."}}
}

func textOf(files []File, name string) string {
	for _, f := range files {
		if strings.HasSuffix(f.Path, name) {
			return f.Content
		}
	}
	return ""
}

func TestConnect(t *testing.T) {
	c := Connection{System: "tracker", Scenario: "triage", Reads: []string{"get_issue"}, Changes: []NewChange{{Function: "assign_issue", Title: "Assign: an issue",
		Arguments: json.RawMessage(assignArgs), When: "When the skills name one person: \"sure\"", Auto: true}}}
	got, err := Connect(pack(agentYML, scenarioYML, outputJSON), c)
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	if want := strings.Replace(agentYML, "tools: []", "tools: [{ref: tracker, functions: [get_issue, assign_issue]}]", 1); textOf(got, AgentFile) != want {
		t.Errorf("agent.yml:\n%s", textOf(got, AgentFile))
	}
	want := strings.NewReplacer("level: 1", "level: 2", "autonomy: advise", "autonomy: act").Replace(scenarioYML) +
		"  tools: [tracker.get_issue]\n  actions: [{id: assign_issue, title: \"Assign: an issue\", function: tracker.assign_issue, input: assign_issue, confirm: none}]\n"
	if textOf(got, "scenario.yml") != want {
		t.Errorf("scenario.yml:\n%s", textOf(got, "scenario.yml"))
	}
	out := textOf(got, "output.schema.json")
	for doc, ok := range map[string]bool{
		`{"reason":"a"}`: true,
		`{"reason":"a","assign_issue":{"issue":"T-1","who":"ann"}}`: true,
		`{"reason":"a","assign_issue":{"issue":"T-1","who":5}}`:     false,
		`{"reason":"a","assign_issue":{"issue":"T-1"}}`:             false,
	} {
		if ps := schema.Check(json.RawMessage(out), json.RawMessage(doc)); (len(ps) == 0) != ok {
			t.Errorf("%s: %v\n%s", doc, ps, out)
		}
	}
	if !strings.Contains(out, c.Changes[0].When[:20]) || !strings.Contains(out, "\n    \"reason\": {\"type\": \"string\"}\n") {
		t.Errorf("schema:\n%s", out)
	}

	// the same again changes nothing
	again := pack(textOf(got, AgentFile), textOf(got, "scenario.yml"), out)
	if twice, err := Connect(again, c); err != nil || len(twice) != 0 {
		t.Errorf("twice: %v %v", twice, err)
	}
	// more changes go last in their order, the functions add up
	next, err := Connect(again, Connection{System: "tracker", Scenario: "triage", Changes: []NewChange{{Function: "add_comment", Arguments: json.RawMessage(`{"type":"object"}`)},
		{Function: "assign_issue", Arguments: json.RawMessage(assignArgs)}, {Function: "Close", Title: "Close", Arguments: json.RawMessage(`{"type":"object"}`)}}})
	text := textOf(next, "scenario.yml")
	first, second, third := strings.Index(text, "{id: assign_issue"), strings.Index(text, "{id: add_comment, title: add_comment, function: tracker.add_comment, input: add_comment, confirm: person}"),
		strings.Index(text, "{id: close, title: Close, function: tracker.Close")
	if err != nil || !strings.Contains(textOf(next, AgentFile), "[get_issue, assign_issue, add_comment, Close]") || first < 0 || second < first || third < second {
		t.Errorf("more changes: %v\n%s", err, text)
	}
	// a single action that takes the whole result leaves no place for a second one
	whole := strings.Replace(scenarioYML, "autonomy: advise", "autonomy: act\n  actions: [{id: a, title: A, function: wiki.write, confirm: none}]", 1)
	if got, err := Connect(pack(agentYML, whole, outputJSON), c); !errors.Is(err, ErrUnsupported) {
		t.Errorf("beside the whole result: %v %v", got, err)
	}
}

// People and models write the same package in many ways.
func TestConnectForms(t *testing.T) {
	c := Connection{System: "tracker", Scenario: "triage", Reads: []string{"get_issue"}, Changes: []NewChange{{Function: "assign_issue", Arguments: json.RawMessage(`{"type":"object"}`), Auto: true}}}
	agents := map[string]string{
		"no tools":    "spec:\n  persona: persona.md\n\n# end\n",
		"empty tools": "spec:\n  tools:\n  persona: persona.md\n",
		"block tools": "spec:\n  tools:\n    - ref: wiki\n      functions:\n        - read\n    # more\n  persona: persona.md\n",
		"same system": "spec:\n  tools:\n    - ref: tracker\n      functions:\n        - find\n  persona: persona.md\n",
		"same indent": "spec:\n  tools:\n  - {ref: wiki, functions: [read]}\n  persona: persona.md\n",
		"in one line": "spec: {tools: [{ref: tracker, functions: [\"a]b\"]}], persona: persona.md}\n",
		"crlf":        "spec:\r\n  tools: []\r\n  persona: persona.md\r\n",
	}
	for name, a := range agents {
		got, err := Connect(pack(a, scenarioYML, outputJSON), c)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		v, _, err := decode(textOf(got, AgentFile))
		b, _ := json.Marshal(v)
		if err != nil || !strings.Contains(string(b), `"assign_issue"`) || !strings.Contains(string(b), `"persona":"persona.md"`) {
			t.Errorf("%s:\n%s", name, textOf(got, AgentFile))
		}
	}
	scenarios := map[string]string{
		"steps in a block": scenarioYML + "  actions:\n    - id: write\n      title: Write\n      function: wiki.write\n      input: page\n      confirm: person\n  approval: {timeout: 1h}\n",
		"it asks already":  scenarioYML + "  actions:\n    - id: assign\n      title: Give it to a person\n      function: tracker.assign_issue\n      input: reason\n      confirm: person\n",
		"text at the end":  scenarioYML + "  note: |\n    one\n    two\n",
	}
	for name, s := range scenarios {
		got, err := Connect(pack(agentYML, s, outputJSON), c)
		text := textOf(got, "scenario.yml")
		if err != nil || strings.Count(text, "function: tracker.assign_issue") != 1 || !strings.Contains(text, "confirm: none") || strings.Contains(s, "Give it to a person") != strings.Contains(text, "Give it to a person") {
			t.Errorf("%s: %v\n%s", name, err, text)
		}
	}
	for name, o := range map[string]string{
		"no properties of its own": `{"type":"object","properties":{}}`,
		"in one line":              `{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}`,
		"the name is taken":        `{"type":"object","properties":{"assign_issue":{"type":"string"}}}`,
	} {
		got, err := Connect(pack(agentYML, scenarioYML, o), c)
		if _, bad := schema.Compile([]byte(textOf(got, "output.schema.json"))); err != nil || bad != nil {
			t.Errorf("%s: %v %v", name, err, bad)
		}
	}
}

func TestConnectUnsupported(t *testing.T) {
	c := Connection{System: "tracker", Scenario: "triage", Reads: []string{"get_issue"}}
	for name, a := range map[string]string{
		"anchor":          "spec:\n  tools: &t []\nx: *t\n",
		"alias":           "x: &t []\nspec:\n  tools: *t\n",
		"list over lines": "spec:\n  tools: [\n    {ref: wiki}\n  ]\n",
	} {
		if got, err := Connect(pack(a, scenarioYML, outputJSON), c); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// The owner agrees in one card to what the core gathers and to what the model calls: the first is no tool of the model.
func TestConnectKeepsGatheredFromTheModel(t *testing.T) {
	gathers := scenarioYML + "  gather:\n    - {id: open, function: tracker.search, items: {path: \"$[*]\"}, max: 5}\n"
	got, err := Connect(pack(agentYML, gathers, outputJSON), Connection{System: "tracker", Scenario: "triage", Reads: []string{"search"}})
	if err != nil || !strings.Contains(textOf(got, AgentFile), "[search]") || textOf(got, "scenario.yml") != "" {
		t.Errorf("%v\n%v", err, got)
	}
	got, err = Connect(pack(agentYML, gathers, outputJSON), Connection{System: "tracker", Scenario: "triage", Reads: []string{"search", "get_issue"}})
	if s := textOf(got, "scenario.yml"); err != nil || !strings.Contains(s, "tools: [tracker.get_issue]") || !strings.Contains(s, "level: 2") {
		t.Errorf("%v\n%s", err, s)
	}
}
