package pkg

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/gather"
)

// checkGather checks what a scenario has the core read before the model.
func checkGather(file string, s *Scenario, agentTools map[string][]string, ps *Problems) {
	sp := s.Spec
	if len(sp.Gather) == 0 {
		return
	}
	var in struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(s.InputSchema, &in) == nil && in.Properties[gather.Field] != nil {
		ps.add(file, "input_schema has a field %q: Charter puts what it gathered there", gather.Field)
	}
	talk := slices.ContainsFunc(sp.Triggers, func(t Trigger) bool { return t.Type == "message" })
	seen, outcome, most := map[string]bool{}, "", 0
	for _, g := range sp.Gather {
		at := "gather." + g.ID
		if seen[g.ID] {
			ps.add(file, "%s: the id is taken", at)
		}
		seen[g.ID], most = true, most+g.Max
		for _, msg := range g.Check() {
			ps.add(file, "%s: %s", at, msg)
		}
		ref, fn, _ := strings.Cut(g.Function, ".")
		switch fns, ok := agentTools[ref]; {
		case ref == "script":
			ps.add(file, "%s: a script of the package cannot be gathered yet: give it to the model in tools", at)
		case agentTools == nil:
		case !ok:
			ps.add(file, "%s: %q is not declared in agent.yml spec.tools", at, ref)
		case len(fns) > 0 && !slices.Contains(fns, fn):
			ps.add(file, "%s: function %q of tool %q is not allowed in agent.yml", at, fn, ref)
		}
		if slices.ContainsFunc(sp.Actions, func(a Action) bool { return a.Function == g.Function }) {
			ps.add(file, "%s: %s is an action of the scenario: only functions that read are gathered", at, g.Function)
		}
		if g.Empty == nil {
			continue
		}
		switch {
		case talk:
			ps.add(file, "%s.empty: a person who wrote would stay without an answer: leave it out in a scenario with a message trigger", at)
		case outcome != "" && outcome != g.Empty.Outcome:
			ps.add(file, "%s.empty: another source ends with %q: the run has one result", at, outcome)
		}
		outcome = g.Empty.Outcome
	}
	if len(sp.Gather) > 1 && most > gather.MaxRecords {
		ps.add(file, "gather: a run takes at most %d records of all its sources, max of them is %d together", gather.MaxRecords, most)
	}
}

// checkGathered: a case says of every source what it gave, and of nothing else.
func checkGathered(file string, sources []gather.Source, given map[string]gather.Given, ps *Problems) {
	for _, s := range sources {
		g, ok := given[s.ID]
		if !ok {
			ps.add(file, "the case has no gathered.%s: say what the system would give, items: [] for nothing", s.ID)
		} else if _, err := s.FromCase(g); err != nil {
			ps.add(file, "gathered.%s: %v", s.ID, err)
		}
	}
	for _, id := range sortedKeys(given) {
		if !slices.ContainsFunc(sources, func(s gather.Source) bool { return s.ID == id }) {
			ps.add(file, "gathered.%s: the scenario gathers nothing of that name", id)
		}
	}
}
