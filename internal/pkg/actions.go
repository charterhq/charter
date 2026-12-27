package pkg

import (
	"encoding/json"
	"io/fs"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/run"
)

// Values of confirm of a step.
const (
	ConfirmNone   = "none"
	ConfirmPerson = "person"
)

// checkActions checks the list of changes of a scenario. agentTools are the functions agent.yml declares by tool; nil –
// they are not known.
func checkActions(file string, s *Scenario, agentTools map[string][]string, ps *Problems) {
	sp := s.Spec
	switch {
	case sp.Autonomy == "act" && len(sp.Actions) == 0:
		ps.add(file, "autonomy act needs spec.actions: the changes a run makes, in their order")
	case sp.Autonomy != "act" && len(sp.Actions) > 0:
		ps.add(file, "spec.actions is only meaningful for autonomy act")
	}
	if sp.Approval != nil && sp.Autonomy != "act" {
		ps.add(file, "approval is only meaningful for autonomy act")
	}
	asks := false
	before := []string{}
	for _, a := range sp.Actions {
		asks = asks || a.Confirm == ConfirmPerson
		if slices.Contains(before, a.ID) {
			ps.add(file, "actions: %s is there twice", a.ID)
		}
		ref, fn, _ := strings.Cut(a.Function, ".")
		if ref == ScriptRef {
			ps.add(file, "action %s: %s is a package script: it only reads, it is no action", a.ID, a.Function)
		} else if agentTools != nil {
			if fns, ok := agentTools[ref]; !ok {
				ps.add(file, "action %s: tool %q is not declared in agent.yml spec.tools", a.ID, ref)
			} else if len(fns) > 0 && !slices.Contains(fns, fn) {
				ps.add(file, "action %s: function %q of tool %q is not allowed in agent.yml", a.ID, fn, ref)
			}
		}
		switch {
		case a.Input == "" && len(sp.Actions) > 1:
			ps.add(file, "action %s needs input: of several steps each takes its arguments from a field of its own", a.ID)
		case a.Input != "" && !schemaHasProperty(s.OutputSchema, a.Input):
			ps.add(file, "action %s: input %q is not a property of the output schema", a.ID, a.Input)
		}
		for _, n := range a.After {
			if !slices.Contains(before, n) {
				ps.add(file, "action %s: after names %q, which is not a step before it", a.ID, n)
			}
		}
		before = append(before, a.ID)
	}
	if sp.Approval != nil && sp.Approval.DistinctApprover && !asks {
		ps.add(file, "approval.distinct_approver needs a step with confirm: person")
	}
}

// loadActionTexts reads the templates of the steps.
func loadActionTexts(file string, s *Scenario, read func(name, what string) (string, bool), ps *Problems) {
	for i := range s.Spec.Actions {
		a := &s.Spec.Actions[i]
		for _, r := range a.Render {
			if _, twice := a.texts[r.Field]; twice {
				ps.add(file, "action %s: render draws %s twice", a.ID, r.Field)
				continue
			}
			if a.texts == nil {
				a.texts = map[string]string{}
			}
			a.texts[r.Field], _ = read(r.Template, "render "+r.Field)
		}
	}
}

// compileActions puts the list into the stored scenario.
func compileActions(rs *run.Scenario, sp ScenarioSpec, question *run.Approval) {
	var steps []run.ActionStep
	for _, a := range sp.Actions {
		steps = append(steps, run.ActionStep{ID: a.ID, Title: a.Title, Function: a.Function, Input: a.Input, Ask: a.Confirm == ConfirmPerson,
			Important: a.Important, Needs: a.After, Render: a.texts, Outcome: a.Outcome})
	}
	rs.SetActions(steps, question)
}

// oldAction is a scenario written before there was a list of changes: the block to put in the place of its fields, "" – the
// scenario is not of that kind.
func oldAction(fsys fs.FS, file string) string {
	b, err := fs.ReadFile(fsys, file)
	if err != nil {
		return ""
	}
	var doc struct {
		Spec struct {
			Action        string `yaml:"action"`
			ActionInput   string `yaml:"action_input"`
			ActionOutcome string `yaml:"action_outcome"`
			ActionRender  []any  `yaml:"action_render"`
			Approval      struct {
				Required *bool `yaml:"required"`
			} `yaml:"approval"`
		} `yaml:"spec"`
	}
	if yaml.Unmarshal(b, &doc) != nil || doc.Spec.Action == "" && doc.Spec.ActionInput == "" && doc.Spec.ActionOutcome == "" &&
		doc.Spec.ActionRender == nil && doc.Spec.Approval.Required == nil {
		return ""
	}
	sp := doc.Spec
	if sp.Action == "" {
		return "without an action the fields go"
	}
	_, fn, _ := strings.Cut(sp.Action, ".")
	confirm := ConfirmNone
	if sp.Approval.Required != nil && *sp.Approval.Required {
		confirm = ConfirmPerson
	}
	out := "actions: [{id: " + stepID(fn) + ", title: <what it does>, function: " + sp.Action
	if sp.ActionInput != "" {
		out += ", input: " + sp.ActionInput
	}
	out += ", confirm: " + confirm
	if sp.ActionRender != nil {
		r, _ := json.Marshal(sp.ActionRender)
		out += ", render: " + string(r)
	}
	if sp.ActionOutcome != "" {
		out += ", outcome: " + sp.ActionOutcome
	}
	return out + "}]"
}

// stepID is an id of a step made of a name of a function.
func stepID(fn string) string {
	id := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '_'
	}, fn)
	if id == "" || id[0] < 'a' || id[0] > 'z' {
		id = "do_" + id
	}
	return id[:min(len(id), 63)]
}

func scenarioFile(name string) string { return path.Join("scenarios", name, "scenario.yml") }
