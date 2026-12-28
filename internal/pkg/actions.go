package pkg

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/render"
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
	case sp.Autonomy == "act" && len(sp.Actions)+len(sp.Changes) == 0:
		ps.add(file, "autonomy act needs spec.actions, the changes a run makes in their order, or spec.changes, those the model makes while it works")
	case sp.Autonomy != "act" && len(sp.Actions) > 0:
		ps.add(file, "spec.actions is only meaningful for autonomy act")
	case sp.Autonomy != "act" && len(sp.Changes) > 0:
		ps.add(file, "spec.changes is only meaningful for autonomy act")
	}
	checkChanges(file, sp, agentTools, ps)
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
		if why := notAChange(a.Function, agentTools); why != "" {
			ps.add(file, "action %s: %s", a.ID, why)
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
		for _, arg := range slices.Sorted(maps.Keys(a.From)) {
			if step, _, _ := strings.Cut(a.From[arg], "."); !slices.Contains(before, step) {
				ps.add(file, "action %s: from.%s takes %q, and %q is not a step before it", a.ID, arg, a.From[arg], step)
			}
			if _, drawn := a.texts[arg]; drawn {
				ps.add(file, "action %s: %s comes both from render and from from", a.ID, arg)
			}
		}
		for _, v := range a.reads {
			if step, _, _ := strings.Cut(v, "."); !slices.Contains(before, step) {
				ps.add(file, "action %s: a template takes .steps.%s, which is not a step before it", a.ID, step)
			}
		}
		before = append(before, a.ID)
	}
	if sp.Approval != nil && sp.Approval.DistinctApprover && !asks {
		ps.add(file, "approval.distinct_approver needs a step with confirm: person")
	}
}

// notAChange says why a function cannot change anything for the agent, "" – it can.
func notAChange(function string, agentTools map[string][]string) string {
	ref, fn, _ := strings.Cut(function, ".")
	if ref == ScriptRef {
		return function + " is a package script: it only reads, it is no action"
	}
	if agentTools == nil {
		return ""
	}
	if fns, ok := agentTools[ref]; !ok {
		return fmt.Sprintf("tool %q is not declared in agent.yml spec.tools", ref)
	} else if len(fns) > 0 && !slices.Contains(fns, fn) {
		return fmt.Sprintf("function %q of tool %q is not allowed in agent.yml", fn, ref)
	}
	return ""
}

// checkChanges checks what the model may change itself. A function is in one list only: else a run could make the same
// change twice, once by the word of the model and once by its answer.
func checkChanges(file string, sp ScenarioSpec, agentTools map[string][]string, ps *Problems) {
	var before []string
	for _, c := range sp.Changes {
		switch {
		case slices.Contains(before, c.Function):
			ps.add(file, "changes: %s is there twice", c.Function)
		case slices.ContainsFunc(sp.Actions, func(a Action) bool { return a.Function == c.Function }):
			ps.add(file, "changes: %s is in actions too: either the model calls it while it works or the list makes it after", c.Function)
		case slices.ContainsFunc(sp.Gather, func(g gather.Source) bool { return g.Function == c.Function }):
			ps.add(file, "changes: %s is in gather, which only reads", c.Function)
		}
		if why := notAChange(c.Function, agentTools); why != "" {
			ps.add(file, "changes: %s", why)
		}
		before = append(before, c.Function)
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
			text, ok := read(r.Template, "render "+r.Field)
			a.texts[r.Field] = text
			if !ok {
				continue
			}
			values, err := render.StepValues(text)
			if err != nil {
				ps.add(file, "action %s: render %s: %v", a.ID, r.Field, err)
			}
			for _, v := range values {
				if ref := v.Step + "." + v.Field; !slices.Contains(a.reads, ref) {
					a.reads = append(a.reads, ref)
				}
			}
		}
	}
}

// compileActions puts the list into the stored scenario.
func compileActions(rs *run.Scenario, sp ScenarioSpec, question *run.Approval) {
	for _, c := range sp.Changes {
		rs.Loop = append(rs.Loop, run.LoopChange{Function: c.Function, Max: c.Max})
		// among the tools whatever asks about rights sees them, and a core of an earlier release refuses the call
		if !slices.Contains(rs.Tools, c.Function) {
			rs.Tools = append(rs.Tools, c.Function)
		}
	}
	var steps []run.ActionStep
	for _, a := range sp.Actions {
		// what a step takes from another it cannot go without
		needs := slices.Clone(a.After)
		for _, v := range slices.Concat(slices.Sorted(maps.Values(a.From)), a.reads) {
			if step, _, _ := strings.Cut(v, "."); !slices.Contains(needs, step) {
				needs = append(needs, step)
			}
		}
		if a.Input != "" && len(a.From) > 0 {
			rs.OutputSchema = json.RawMessage(draft.WithoutArguments(string(rs.OutputSchema), a.Input, slices.Sorted(maps.Keys(a.From))))
		}
		steps = append(steps, run.ActionStep{ID: a.ID, Title: a.Title, Function: a.Function, Input: a.Input, Ask: a.Confirm == ConfirmPerson,
			Important: a.Important, Needs: needs, Render: a.texts, From: a.From, Reads: a.reads, Outcome: a.Outcome})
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
