package pkg

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/run"
)

// The topology of an agent (spec 012, contracts/api.md, GET /v1/agents/{name}/topology): its object
// and scenarios with the steps a run of each goes through, built from the stored package field by
// field. What is inside – instructions, persona, templates, knowledge, parameter values, descriptions
// of schema fields, channels, people – is not here: a reader without the right to the files of the
// package (a future builder, 010) reads it too.

// TopologyDoc is the topology of a version of an agent.
type TopologyDoc struct {
	Agent       string         `json:"agent"`
	Version     string         `json:"version"`
	Digest      string         `json:"digest"`
	Description string         `json:"description,omitempty"`
	Fallback    string         `json:"fallback,omitempty"`
	Object      *TopoObject    `json:"object"`
	Scenarios   []TopoScenario `json:"scenarios"`
}

// TopoObject is the object of an agent: its stages in the order of the package and its transitions.
type TopoObject struct {
	Stages      []TopoStage      `json:"stages"`
	Transitions []TopoTransition `json:"transitions"`
}

// TopoStage is a stage of the object.
type TopoStage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// TopoTransition is a move between stages; scenario is the compiled scenario that makes it.
type TopoTransition struct {
	Scenario string `json:"scenario"`
	From     string `json:"from"`
	To       string `json:"to"`
	Label    string `json:"label,omitempty"`
}

// TopoScenario is a scenario: how it starts and the steps of its rail.
type TopoScenario struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Kind        string        `json:"kind"` // scenario, transition, object_action
	Label       string        `json:"label,omitempty"`
	Triggers    []TopoTrigger `json:"triggers"`
	Rail        []RailStep    `json:"rail"`
}

// TopoTrigger is how a scenario starts.
type TopoTrigger struct {
	Type     string `json:"type"`
	Source   string `json:"source,omitempty"`
	Schedule string `json:"schedule,omitempty"`
}

// RailStep is a step of the run of a scenario, by the names of run.State in the order of the machine;
// by says who decides at it: the core, the model or a person. Only the fields of its step are set;
// the fields of the input and the output and the tools of the model are there even when empty.
type RailStep struct {
	Step string `json:"step"`
	By   string `json:"by"`

	Fields       *[]RailField  `json:"fields,omitempty"`
	Outcomes     []RailOutcome `json:"outcomes,omitempty"`
	Class        string        `json:"class,omitempty"`
	Autonomy     string        `json:"autonomy,omitempty"`
	MaxSteps     int           `json:"max_steps,omitempty"`
	MaxToolCalls int           `json:"max_tool_calls,omitempty"`
	Tools        *[]RailTool   `json:"tools,omitempty"`
	Checks       bool          `json:"checks,omitempty"`
	Approvers    []string      `json:"approvers,omitempty"`
	Distinct     bool          `json:"distinct_approver,omitempty"`
	Timeout      string        `json:"timeout,omitempty"`
	Function     string        `json:"function,omitempty"`
	Builtin      bool          `json:"builtin,omitempty"`
	Reply        bool          `json:"reply,omitempty"`
}

// RailField is a field of the input or the output: its name, title and type, never its description.
type RailField struct {
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// RailOutcome is a result a run may come to.
type RailOutcome struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Polarity string `json:"polarity"`
}

// RailTool is a tool the model may call: a function, a pattern of functions or a built-in.
type RailTool struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // function, change, pattern, builtin
}

// Topology is the topology of the stored package p of version and digest.
func Topology(p Stored, agent, version, digest string) TopologyDoc {
	doc := TopologyDoc{Agent: agent, Version: version, Digest: digest, Description: p.Agent.Spec.Description,
		Fallback: p.Agent.Spec.Fallback, Scenarios: []TopoScenario{}}
	transitionLabel := map[string]string{}
	if o := p.Object; o != nil {
		doc.Object = &TopoObject{Stages: []TopoStage{}, Transitions: []TopoTransition{}}
		for _, s := range o.Stages {
			doc.Object.Stages = append(doc.Object.Stages, TopoStage{ID: s.ID, Title: s.Title})
		}
		for _, t := range o.Transitions {
			name := run.TransitionPrefix + t.To
			transitionLabel[name] = t.Label
			doc.Object.Transitions = append(doc.Object.Transitions, TopoTransition{Scenario: name, From: t.From, To: t.To, Label: t.Label})
		}
	}
	// the scenarios of the package by name, then the transitions in the order of the object
	var names []string
	for name, s := range p.Scenarios {
		if s.Transition == nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if doc.Object != nil {
		for _, t := range doc.Object.Transitions {
			if _, ok := p.Scenarios[t.Scenario]; ok {
				names = append(names, t.Scenario)
			}
		}
	}
	for _, name := range names {
		s := p.Scenarios[name]
		ts := TopoScenario{Name: name, Description: s.Description, Kind: "scenario", Triggers: []TopoTrigger{}, Rail: rail(s)}
		switch {
		case s.Transition != nil:
			ts.Kind, ts.Label = "transition", transitionLabel[name]
		case s.ObjectAction():
			ts.Kind, ts.Label = "object_action", s.Object.Label
		}
		for _, t := range s.Triggers {
			ts.Triggers = append(ts.Triggers, TopoTrigger{Type: t.Type, Source: t.Source, Schedule: t.Schedule})
		}
		doc.Scenarios = append(doc.Scenarios, ts)
	}
	return doc
}

// rail is the steps a run of s goes through, as the machine of a run takes them (internal/run/steps.go).
func rail(s run.Scenario) []RailStep {
	first := RailStep{Step: string(run.Preparing), By: "core", Fields: schemaFields(s.InputSchema)}
	if len(s.Gather) > 0 {
		read := []RailTool{}
		for _, g := range s.Gather {
			read = append(read, RailTool{Name: g.Function, Kind: "function"})
		}
		first.Tools = &read
	}
	out := []RailStep{first}
	if s.Transition == nil {
		tools := []RailTool{}
		for _, t := range s.Tools {
			kind := "function"
			switch {
			case strings.HasPrefix(t, "@"):
				kind = "builtin"
			case strings.Contains(t, "*"):
				kind = "pattern"
			case slices.ContainsFunc(s.Loop, func(c run.LoopChange) bool { return c.Function == t }):
				kind = "change"
			}
			tools = append(tools, RailTool{Name: t, Kind: kind})
		}
		out = append(out, RailStep{Step: string(run.Modeling), By: "model", Class: s.ModelClass, Autonomy: s.Autonomy,
			MaxSteps: s.MaxSteps, MaxToolCalls: s.MaxToolCalls, Tools: &tools})
	}
	if len(s.OutputSchema) > 0 {
		v := RailStep{Step: string(run.Validating), By: "core", Fields: schemaFields(s.OutputSchema)}
		for _, o := range s.Outcomes {
			v.Outcomes = append(v.Outcomes, RailOutcome{ID: o.ID, Label: o.Label, Polarity: o.Polarity})
		}
		out = append(out, v)
	}
	if s.Checks != nil {
		out = append(out, RailStep{Step: string(run.Checking), By: "core", Checks: true})
	}
	steps, a := s.Changes(), s.Approval
	if a == nil && slices.ContainsFunc(steps, func(c run.ActionStep) bool { return c.Ask }) {
		if a = s.Asking(); a == nil {
			a = &run.Approval{}
		}
	}
	person := func() {
		approvers := a.Approvers
		if len(approvers) == 0 {
			approvers = []string{"owner"}
		}
		st := RailStep{Step: string(run.Approving), By: "person", Approvers: approvers, Distinct: a.DistinctApprover}
		if a.Timeout > 0 {
			st.Timeout = time.Duration(a.Timeout).String()
		}
		out = append(out, st)
	}
	if len(steps) == 0 && a != nil {
		person()
	}
	if strings.HasPrefix(s.Action, "@") && len(steps) == 0 && s.Autonomy == "act" {
		out = append(out, RailStep{Step: string(run.Executing), By: "core", Function: s.Action, Builtin: true})
	}
	asked := false
	for _, c := range steps {
		if c.Ask && !asked { // one question for it and everything after it
			asked = true
			person()
		}
		out = append(out, RailStep{Step: string(run.Executing), By: "core", Function: c.Function})
	}
	if s.Transition == nil {
		out = append(out, RailStep{Step: string(run.Responding), By: "core", Reply: true})
	}
	return out
}

// schemaFields are the properties of a JSON schema in the order it names them, without their
// descriptions; a schema that does not decode has none.
func schemaFields(raw json.RawMessage) *[]RailField {
	out := []RailField{}
	if len(raw) == 0 {
		return &out
	}
	var s struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	if json.Unmarshal(raw, &s) != nil || len(s.Properties) == 0 {
		return &out
	}
	required := map[string]bool{}
	for _, r := range s.Required {
		required[r] = true
	}
	dec := json.NewDecoder(bytes.NewReader(s.Properties))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return &out
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return &out
		}
		var prop struct {
			Title string `json:"title"`
			Type  any    `json:"type"`
			Enum  []any  `json:"enum"`
		}
		if err := dec.Decode(&prop); err != nil {
			return &out
		}
		name, _ := key.(string)
		typ := "any"
		switch v := prop.Type.(type) {
		case string:
			typ = v
		case []any:
			for _, x := range v {
				if str, ok := x.(string); ok && str != "null" {
					typ = str
					break
				}
			}
		}
		if typ == "any" && len(prop.Enum) > 0 {
			typ = "enum"
		}
		out = append(out, RailField{Name: name, Title: prop.Title, Type: typ, Required: required[name]})
	}
	return &out
}
