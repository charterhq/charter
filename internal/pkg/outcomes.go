package pkg

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/run"
)

// checkOutcomes checks the results of the agent and their use: an id once, a scenario narrows the list
// of the agent only to its ids, the result of an action is among the scenario's and needs an action,
// the result of a transition is one of the agent's. The polarity is checked by the schema. The field
// the model names the result in is the core's; without an object output the model cannot name one.
func checkOutcomes(p *Package, ps, warns *Problems) {
	a := p.Agent.Spec
	known := map[string]bool{}
	for _, o := range a.Outcomes {
		if known[o.ID] {
			ps.add("agent.yml", "outcome %q is declared twice", o.ID)
		}
		known[o.ID] = true
	}
	for name, s := range p.Scenarios {
		file := "scenarios/" + name + "/scenario.yml"
		ids := declared(a.Outcomes, s.Spec.Outcomes)
		if f := reservedField(s.OutputSchema); f != "" {
			ps.add(file, "scenario %s: %s is reserved", name, f)
		} else if len(ids) > 0 && !run.ObjectRoot(s.OutputSchema) {
			warns.add(file, "scenario %s: the output is not an object, the model cannot name the result of a run", name)
		}
		if s.Spec.Outcomes != nil {
			for _, id := range *s.Spec.Outcomes {
				if !known[id] {
					ps.add(file, "scenario %s: unknown outcome %q", name, id)
				}
			}
		}
		for _, g := range s.Spec.Gather {
			if g.Empty != nil && !slices.Contains(ids, g.Empty.Outcome) {
				ps.add(file, "scenario %s: outcome %q of gather.%s is not among its outcomes", name, g.Empty.Outcome, g.ID)
			}
		}
		for _, st := range s.Spec.Actions {
			if st.Outcome != "" && !slices.Contains(ids, st.Outcome) {
				ps.add(file, "scenario %s: outcome %q of action %s is not among its outcomes", name, st.Outcome, st.ID)
			}
		}
	}
	if a.Object == nil {
		return
	}
	for _, tr := range a.Object.Transitions {
		if tr.Outcome != "" && !known[tr.Outcome] {
			ps.add("agent.yml", "transition %s→%s: unknown outcome %q", tr.From, tr.To, tr.Outcome)
		}
	}
}

// reservedField is a field of the output with the prefix of the core, empty when there is none.
func reservedField(output json.RawMessage) string {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(output, &s)
	for _, f := range sortedKeys(s.Properties) {
		if strings.HasPrefix(f, run.ReservedPrefix) {
			return f
		}
	}
	return ""
}

// declared are the ids of the results a scenario declares: all of the agent's without a list of its
// own, the ones it names otherwise.
func declared(agent []Outcome, narrowed *[]string) []string {
	if narrowed != nil {
		return *narrowed
	}
	ids := make([]string, len(agent))
	for i, o := range agent {
		ids[i] = o.ID
	}
	return ids
}

// scenarioOutcomes are the results a run of the scenario may come to, with their words and polarity.
func scenarioOutcomes(p *Package, s *Scenario) []run.Outcome {
	var out []run.Outcome
	for _, id := range declared(p.Agent.Spec.Outcomes, s.Spec.Outcomes) {
		if o, ok := agentOutcome(p, id); ok {
			out = append(out, o)
		}
	}
	return out
}

// transitionOutcomes: a run of a transition declares a result only when the transition names one.
func transitionOutcomes(p *Package, tr Transition) []run.Outcome {
	if o, ok := agentOutcome(p, tr.Outcome); ok {
		return []run.Outcome{o}
	}
	return nil
}

func agentOutcome(p *Package, id string) (run.Outcome, bool) {
	for _, o := range p.Agent.Spec.Outcomes {
		if o.ID == id {
			return run.Outcome{ID: o.ID, Label: o.Label, Polarity: o.Polarity}, true
		}
	}
	return run.Outcome{}, false
}
