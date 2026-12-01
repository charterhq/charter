package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

const outcomes = `  outcomes:
    - {id: ticket_created, label: Ticket created, polarity: positive}
    - {id: handed_over, label: Handed to a person, polarity: neutral}
    - {id: refused, label: Refused, polarity: negative}
`

// withOutcomes declares three results of the agent and a tool its action may call.
func withOutcomes(m fstest.MapFS) {
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n"+outcomes)
	replace(m, "agent.yml", "  tools: []\n", "  tools:\n    - {ref: tracker, functions: [add_comment]}\n")
}

func stored(t *testing.T, m fstest.MapFS) pkg.Stored {
	t.Helper()
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatalf("problems:\n%v", problems)
	}
	raw, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// Story 3, scenario 11: the results of the agent reach its scenarios, a scenario narrows them, a
// successful action and a transition name theirs.
func TestOutcomesCompile(t *testing.T) {
	m := example(t)
	withOutcomes(m)
	s := stored(t, m).Scenarios["classify"]
	if len(s.Outcomes) != 3 || s.Outcomes[0].ID != "ticket_created" || s.Outcomes[0].Label != "Ticket created" || s.Outcomes[2].Polarity != "negative" {
		t.Fatalf("all results of the agent: %+v", s.Outcomes)
	}

	m = example(t)
	withOutcomes(m)
	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n",
		"  autonomy: act\n  action: tracker.add_comment\n  outcomes: [ticket_created, refused]\n  action_outcome: ticket_created\n")
	if s = stored(t, m).Scenarios["classify"]; len(s.Outcomes) != 2 || s.ActionOutcome != "ticket_created" {
		t.Fatalf("narrowed: %+v %q", s.Outcomes, s.ActionOutcome)
	}

	m = example(t)
	withOutcomes(m)
	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  outcomes: []\n")
	if s = stored(t, m).Scenarios["classify"]; len(s.Outcomes) != 0 {
		t.Fatalf("[] declares none: %+v", s.Outcomes)
	}

	// a transition: with outcome its run declares that one result, without – none
	m = example(t)
	withTransition(m)
	replace(m, "agent.yml", "  memory: object\n", "  memory: object\n"+outcomes)
	replace(m, "agent.yml", "result_artifacts: .artifacts}", "result_artifacts: .artifacts, outcome: ticket_created}")
	tr := stored(t, m).Scenarios["@transition/review"]
	if tr.Transition.Outcome != "ticket_created" || len(tr.Outcomes) != 1 || tr.Outcomes[0].Polarity != "positive" {
		t.Fatalf("transition: %+v %+v", tr.Transition, tr.Outcomes)
	}
}

func TestOutcomeProblems(t *testing.T) {
	cases := []struct {
		name string
		edit func(m fstest.MapFS)
		want string
	}{
		{"duplicate id", func(m fstest.MapFS) {
			replace(m, "agent.yml", "  memory: none\n", "  memory: none\n"+outcomes+"    - {id: refused, label: Again, polarity: negative}\n")
		}, `outcome "refused" is declared twice`},
		{"wrong polarity", func(m fstest.MapFS) {
			replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  outcomes:\n    - {id: done, label: Done, polarity: good}\n")
		}, "polarity"},
		{"bad id", func(m fstest.MapFS) {
			replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  outcomes:\n    - {id: Done, label: Done, polarity: positive}\n")
		}, "id"},
		{"unknown id in a scenario", func(m fstest.MapFS) {
			withOutcomes(m)
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  outcomes: [ticket_created, won]\n")
		}, `scenario classify: unknown outcome "won"`},
		{"action_outcome not among the scenario's", func(m fstest.MapFS) {
			withOutcomes(m)
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n",
				"  autonomy: act\n  action: tracker.add_comment\n  outcomes: [refused]\n  action_outcome: ticket_created\n")
		}, `action_outcome "ticket_created" is not among its outcomes`},
		{"action_outcome without an action", func(m fstest.MapFS) {
			withOutcomes(m)
			replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  action_outcome: ticket_created\n")
		}, "action_outcome needs an action"},
		{"reserved field in the output schema", func(m fstest.MapFS) {
			replace(m, "scenarios/classify/output.schema.json", `"properties": {`, `"properties": {"_charter_outcome": {"type": "string"},`)
		}, "scenario classify: _charter_outcome is reserved"},
		{"unknown outcome of a transition", func(m fstest.MapFS) {
			withTransition(m)
			replace(m, "agent.yml", "result_artifacts: .artifacts}", "result_artifacts: .artifacts, outcome: won}")
		}, `transition request→review: unknown outcome "won"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			c.edit(m)
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want a problem with %q, got:\n%v", c.want, problems)
			}
		})
	}
}

// Results with an output that is not an object: the model cannot name one, the package loads with a
// warning; with an object output there is none.
func TestOutcomesWithoutObjectOutputWarn(t *testing.T) {
	m := example(t)
	withOutcomes(m)
	p, problems := pkg.Load(m)
	if problems != nil || strings.Contains(p.Warnings.Error(), "cannot name the result") {
		t.Fatalf("object output: problems %v, warnings %v", problems, p.Warnings)
	}
	m = example(t)
	withOutcomes(m)
	m["scenarios/classify/output.schema.json"].Data = []byte(`{"type": "array"}`)
	p, problems = pkg.Load(m)
	if problems != nil || !strings.Contains(p.Warnings.Error(), "scenario classify: the output is not an object") {
		t.Fatalf("array output: problems %v, warnings %v", problems, p.Warnings)
	}
}
