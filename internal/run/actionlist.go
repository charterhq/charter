package run

import "strings"

// ActionStep is one change of the list of a scenario.
type ActionStep struct {
	// ID names the step in the scenario: other steps, templates and answers of people name it by this.
	ID string `json:"id"`
	// Title is what it does, for people.
	Title string `json:"title,omitempty"`
	// Function is the function that makes the change: "system.function".
	Function string `json:"function"`
	// Input is the output field with the arguments, null there – the step is left out; empty – the whole output.
	Input string `json:"input,omitempty"`
	// Ask: the package wants a person to agree. The system may want it all the same.
	Ask bool `json:"ask,omitempty"`
	// Important: not done, it keeps back every step after it.
	Important bool `json:"important,omitempty"`
	// Needs are the steps before it that it stands on.
	Needs []string `json:"needs,omitempty"`
	// From are arguments taken from the answers of steps before it, "step.field" by argument; Reads are the values of them
	// the templates of Render take. A step needs every step it takes a value from.
	From  map[string]string `json:"from,omitempty"`
	Reads []string          `json:"reads,omitempty"`
	// Render are fields of the arguments a template draws from the result, by field.
	Render map[string]string `json:"render,omitempty"`
	// Outcome is the result of the run the step sets once it is done.
	Outcome string `json:"outcome,omitempty"`
}

// ActionList stands in the field of the single action of a scenario a core of an earlier release cannot carry out:
// there is no such function, so a run fails there and does not answer as if there were nothing to do.
const ActionList = "@actions"

// SingleAction is the id of the step of a version stored before steps had ids.
const SingleAction = "action"

// Changes are the steps of the scenario in their order. A built-in function of the core (a transition of an object, a
// publication) is not a change of a system and is not among them.
func (s Scenario) Changes() []ActionStep {
	if len(s.Actions) > 0 {
		return s.Actions
	}
	if s.Autonomy != "act" || s.Action == "" || strings.HasPrefix(s.Action, "@") {
		return nil
	}
	return []ActionStep{{ID: SingleAction, Function: s.Action, Input: s.ActionInput, Ask: s.Approval != nil,
		Render: s.ActionRender, Outcome: s.ActionOutcome}}
}

// Asking is how the question about the changes is asked; nil – by the defaults of the core.
func (s Scenario) Asking() *Approval {
	if len(s.Actions) > 0 {
		return s.Question
	}
	return s.Approval
}

// SetActions writes the list and what a core of an earlier release reads of it: a single step means the same there,
// more of them are marked with ActionList.
func (s *Scenario) SetActions(steps []ActionStep, question *Approval) {
	s.Actions, s.Question = steps, question
	s.Action, s.ActionInput, s.ActionRender, s.ActionOutcome, s.Approval = "", "", nil, "", nil
	switch len(steps) {
	case 0:
	case 1:
		a := steps[0]
		s.Action, s.ActionInput, s.ActionRender, s.ActionOutcome = a.Function, a.Input, a.Render, a.Outcome
		if a.Ask {
			if s.Approval = question; question == nil {
				s.Approval = &Approval{}
			}
		}
	default:
		s.Action = ActionList
	}
}
