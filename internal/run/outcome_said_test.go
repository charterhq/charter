package run

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

var saidOutcomes = []Outcome{
	{ID: "resolved", Label: "Resolved", Polarity: "positive"},
	{ID: "escalated", Label: "Escalated", Polarity: "neutral"},
}

// The field of the result goes into an object output schema of a scenario with results, as an enum of
// its ids and null, required; the instructions get a line per result. Nothing changes without results,
// for a transition, without a schema or with an output that is not an object.
func TestOutcomeSchema(t *testing.T) {
	scn := Scenario{Outcomes: saidOutcomes,
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["reply"],"properties":{"reply":{"type":"string"}}}`)}
	var got struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []any `json:"enum"`
		} `json:"properties"`
		Additional bool `json:"additionalProperties"`
	}
	if err := json.Unmarshal(outcomeSchema(scn), &got); err != nil {
		t.Fatal(err)
	}
	field, ok := got.Properties[OutcomeField]
	if !ok || !slices.Equal(got.Required, []string{"reply", OutcomeField}) || got.Additional || len(got.Properties) != 2 {
		t.Fatalf("schema %+v", got)
	}
	if len(field.Enum) != 3 || field.Enum[0] != "resolved" || field.Enum[1] != "escalated" || field.Enum[2] != nil {
		t.Fatalf("enum %v", field.Enum)
	}
	in := outcomeInstructions(scn, "Answer the question.")
	if !strings.HasPrefix(in, "Answer the question.\n\n") || !strings.Contains(in, "- resolved: Resolved\n") || !strings.Contains(in, "- escalated: Escalated\n") {
		t.Fatalf("instructions %q", in)
	}

	off := map[string]Scenario{
		"no results":   {OutputSchema: scn.OutputSchema},
		"transition":   {Outcomes: saidOutcomes, OutputSchema: scn.OutputSchema, Transition: &Transition{To: "done"}},
		"no schema":    {Outcomes: saidOutcomes},
		"array output": {Outcomes: saidOutcomes, OutputSchema: json.RawMessage(`{"type":"array"}`)},
	}
	for name, s := range off {
		if string(outcomeSchema(s)) != string(s.OutputSchema) || outcomeInstructions(s, "x") != "x" {
			t.Errorf("%s: the field is added", name)
		}
		out := json.RawMessage(`{"reply":"r","_charter_outcome":"resolved"}`)
		if rest, said := takeOutcome(s, out); string(rest) != string(out) || said != nil {
			t.Errorf("%s: the field is taken", name)
		}
	}
}

// The field is taken out of the output; its value is what the model said: a string, nil for null or
// nothing, the JSON of anything else.
func TestTakeOutcome(t *testing.T) {
	scn := Scenario{Outcomes: saidOutcomes, OutputSchema: json.RawMessage(`{"type":"object"}`)}
	for out, want := range map[string]string{
		`{"reply":"r","_charter_outcome":"resolved"}`: "resolved",
		`{"reply":"r","_charter_outcome":"made up"}`:  "made up",
		`{"reply":"r","_charter_outcome":null}`:       "<nil>",
		`{"reply":"r"}`:                               "<nil>",
		`{"reply":"r","_charter_outcome":3}`:          "3",
	} {
		rest, said := takeOutcome(scn, json.RawMessage(out))
		got := "<nil>"
		if said != nil {
			got = *said
		}
		if got != want || strings.Contains(string(rest), OutcomeField) || !strings.Contains(string(rest), `"reply":"r"`) {
			t.Errorf("%s: said %s, rest %s", out, got, rest)
		}
	}
}

// A name of the core with a space before it is the field all the same; one of the package stays as it was written.
func TestNamesOfTheCoreWithSpaces(t *testing.T) {
	rest, s := takeSaid(json.RawMessage(`{"reply":"ok"," _charter_title":"Digest","_charter_offer":[]," _charter_offer":["x"]," mine":1}`))
	if string(rest) != `{" mine":1,"reply":"ok"}` || string(s[TitleField]) != `"Digest"` || string(s[OfferField]) != `[]` {
		t.Errorf("%s %s", rest, s)
	}
}
