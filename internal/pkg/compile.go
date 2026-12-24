package pkg

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
)

// Stored is what the registry keeps for an agent version: the card as written
// and the scenarios in the form the run engine executes.
type Stored struct {
	Agent       Agent                     `json:"agent"`
	Persona     string                    `json:"persona"`
	Scenarios   map[string]run.Scenario   `json:"scenarios"`
	Connections map[string]run.Connection `json:"connections,omitempty"`
	// Object is the business object of an agent with memory: object.
	Object *run.ObjectSpec `json:"object,omitempty"`
	// Skills are the skills of the version; their text is in the instructions of the scenarios.
	Skills []run.SkillInfo `json:"skills,omitempty"`
	// Systems are what the package describes itself, by name.
	Systems integration.OwnSystems `json:"systems,omitempty"`
}

// Compile turns a validated package into the stored form.
func Compile(p *Package) (json.RawMessage, error) {
	st := Stored{Agent: p.Agent, Persona: p.Persona, Scenarios: map[string]run.Scenario{}, Skills: SkillInfos(p.SkillFiles), Systems: p.Systems}
	skills := skillsSection(p.SkillFiles)
	if o := p.Agent.Spec.Object; o != nil {
		st.Object = &run.ObjectSpec{Schema: string(p.ObjectSchema), Opener: p.ObjectOpener, Labels: o.Labels}
		for _, v := range o.Views {
			st.Object.Views = append(st.Object.Views, run.ViewSpec{ID: v.ID, Title: v.Title, Template: p.ViewTemplates[v.ID]})
		}
		for _, s := range o.Stages {
			rs := run.Stage{ID: s.ID, Title: s.Title}
			for _, a := range s.Artifacts {
				rs.Artifacts = append(rs.Artifacts, run.ArtifactSlot{Kind: a.Kind, Title: a.Title})
			}
			st.Object.Stages = append(st.Object.Stages, rs)
		}
		for _, tr := range o.Transitions {
			if tr.Action == "" {
				// a move people make: no scenario, nothing to confirm
				st.Object.Transitions = append(st.Object.Transitions, run.TransitionView{From: tr.From, To: tr.To, On: tr.On, Requires: tr.Requires,
					Label: tr.Label, Hint: tr.Hint, Checks: p.TransitionChecks[tr.To], Prepare: prepareOf(p, tr)})
				continue
			}
			approvers := tr.Approvers
			if len(approvers) == 0 {
				approvers = []string{"owner"}
			}
			ra := &run.Approval{OnTimeout: "cancel", Approvers: approvers}
			if tr.Timeout != "" {
				d, err := time.ParseDuration(tr.Timeout)
				if err != nil {
					return nil, fmt.Errorf("transition to %s: timeout: %w", tr.To, err)
				}
				ra.Timeout = run.Duration(d)
			}
			st.Scenarios[run.TransitionPrefix+tr.To] = run.Scenario{
				Name: run.TransitionPrefix + tr.To, Level: 2, Autonomy: "act", Action: tr.Action, Approval: ra,
				Memory: p.Agent.Spec.Memory, Instructions: "transition " + tr.From + " -> " + tr.To, NoJournalBodies: p.Agent.Spec.NoBodies(),
				Transition: &run.Transition{From: tr.From, To: tr.To, Requires: tr.Requires, Params: p.TransitionParams[tr.To],
					ResultArtifacts: tr.ResultArtifacts, Outcome: tr.Outcome},
				Outcomes: transitionOutcomes(p, tr),
			}
			st.Object.Transitions = append(st.Object.Transitions, run.TransitionView{From: tr.From, To: tr.To, Requires: tr.Requires,
				Approvers: approvers, Action: tr.Action, Label: tr.Label, Hint: tr.Hint, Checks: p.TransitionChecks[tr.To],
				Params: p.TransitionParams[tr.To], Prepare: prepareOf(p, tr)})
		}
	}
	for name, s := range p.Scenarios {
		rs := run.Scenario{
			Name:            name,
			Description:     s.Metadata.Description,
			Level:           s.Spec.Level,
			ModelClass:      p.Agent.Spec.Model.Class,
			ModelParams:     modelParams(p.Agent.Spec.Model.Params, s.Spec.ModelParams),
			Instructions:    p.Persona + "\n\n" + s.Instructions + skills,
			InputSchema:     s.InputSchema,
			OutputSchema:    s.OutputSchema,
			Tools:           expandTools(p.Agent.Spec.Tools, s.Spec.Tools),
			MaxSteps:        p.Agent.Spec.Budgets.MaxSteps,
			MaxToolCalls:    p.Agent.Spec.Budgets.MaxToolCalls,
			Autonomy:        s.Spec.Autonomy,
			Action:          s.Spec.Action,
			ActionInput:     s.Spec.ActionInput,
			Idempotency:     s.Spec.Idempotency.OnRepeat,
			Template:        s.Template,
			ActionRender:    s.ActionTexts,
			Memory:          p.Agent.Spec.Memory,
			Knowledge:       knowledgeDocs(p, p.Agent.Spec.Knowledge),
			NoJournalBodies: p.Agent.Spec.NoBodies(),
			Outcomes:        scenarioOutcomes(p, s),
			ActionOutcome:   s.Spec.ActionOutcome,
		}
		if len(s.Spec.Params) > 0 {
			rs.Params = ParamDefaults(s.Spec.Params)
		}
		rs.Functions = p.compileFunctions(s.Spec.Tools)
		if c := s.Spec.Checks; c != nil {
			rs.Checks = &run.Checks{Template: s.ChecksText}
			if c.Count != nil {
				rs.Checks.CountItems, rs.Checks.CountBy = c.Count.Items, c.Count.By
			}
		}
		for _, t := range s.Spec.Triggers {
			rs.Triggers = append(rs.Triggers, run.Trigger{Type: t.Type, Source: t.Source, Schedule: t.Schedule})
		}
		if o := s.Spec.Object; o != nil {
			rs.Object = &run.ScenarioObject{Label: o.Label, Reads: o.Reads, Writes: o.Writes}
		}
		for _, to := range s.Spec.Starts {
			if to == run.PrepareAction {
				rs.Starts = append(rs.Starts, prepareStart(p))
				continue
			}
			if t := p.Scenarios[to]; t != nil && t.Spec.Object != nil {
				rs.Starts = append(rs.Starts, run.Start{Scenario: to, Label: t.Spec.Object.Label, Description: t.Metadata.Description})
			}
		}
		if a := s.Spec.Approval; a != nil && a.Required {
			ra := &run.Approval{OnTimeout: a.OnTimeout, DistinctApprover: a.DistinctApprover}
			if a.Timeout != "" {
				d, err := time.ParseDuration(a.Timeout)
				if err != nil {
					return nil, fmt.Errorf("scenario %s: approval timeout: %w", name, err)
				}
				ra.Timeout = run.Duration(d)
			}
			rs.Approval = ra
		}
		st.Scenarios[name] = rs
	}
	for name, c := range p.Connections {
		rc := run.Connection{Name: name, Team: c.Metadata.Team, Owner: c.Metadata.Owner, Scenarios: c.Spec.Scenarios,
			Status: c.Spec.Status, Channels: c.Spec.Channels, Params: c.Spec.Params,
			Knowledge: knowledgeDocs(p, c.Spec.Knowledge)}
		for _, sn := range c.Spec.Scenarios {
			s := p.Scenarios[sn]
			if s == nil || len(s.Spec.Params) == 0 {
				continue
			}
			vals := ParamDefaults(s.Spec.Params)
			for pn := range s.Spec.Params {
				if v, ok := c.Spec.Params[pn]; ok {
					vals[pn] = v
				}
			}
			if rc.ScenarioParams == nil {
				rc.ScenarioParams = map[string]map[string]any{}
			}
			rc.ScenarioParams[sn] = vals
		}
		for src, t := range c.Spec.Triggers {
			if rc.Triggers == nil {
				rc.Triggers = map[string]run.ConnectionTrigger{}
			}
			ct := run.ConnectionTrigger{Receiver: t.Receiver, Schedule: t.Schedule, Users: t.Users, Groups: t.Groups, Channels: t.Channels, Event: t.Event}
			if t.Input != nil {
				b, err := json.Marshal(t.Input)
				if err != nil {
					return nil, fmt.Errorf("connection %s, trigger %s: input: %w", name, src, err)
				}
				ct.Input = b
			}
			rc.Triggers[src] = ct
		}
		if st.Connections == nil {
			st.Connections = map[string]run.Connection{}
		}
		st.Connections[name] = rc
	}
	if st.Object != nil {
		for _, ref := range p.Agent.Spec.Scenarios {
			if sc := st.Scenarios[ref.Name]; sc.ObjectAction() {
				o := sc.Object
				var checks string
				if ps := p.Scenarios[ref.Name]; ps != nil {
					checks = ps.ObjectChecks
				}
				st.Object.Actions = append(st.Object.Actions, run.ObjectAction{Scenario: ref.Name, Label: o.Label, Reads: o.Reads, Writes: o.Writes, Checks: checks})
			}
		}
	}
	return json.Marshal(st)
}

// expandTools resolves scenario tools to "ref.function" names. A bare ref stands for the functions
// agent.yml allows for it, or for every function of the server when agent.yml lists none ("ref.*").
func expandTools(agent []Tool, scenario []string) []string {
	allowed := map[string][]string{}
	for _, t := range agent {
		allowed[t.Ref] = t.Functions
	}
	var out []string
	for _, t := range scenario {
		ref, fn, ok := strings.Cut(t, ".")
		switch {
		case strings.HasPrefix(t, "@"):
			out = append(out, t) // a built-in function of the core
		case ok && fn != "":
			out = append(out, t)
		case len(allowed[ref]) > 0:
			for _, f := range allowed[ref] {
				out = append(out, ref+"."+f)
			}
		default:
			out = append(out, ref+".*")
		}
	}
	return out
}

// skillsSection is the part of the instructions with the skills of the agent: they are instructions
// the model follows, unlike knowledge, which is data.
func skillsSection(skills []SkillFiles) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Skills\n\nInstructions from skills of this agent: follow them like the instructions above.\n")
	for _, s := range skills {
		b.WriteString("\n### Skill " + s.Name + "\n")
		for _, f := range s.Files {
			if len(s.Files) > 1 {
				b.WriteString("\n#### " + f.Path + "\n")
			}
			b.WriteString("\n" + strings.TrimRight(f.Text, "\n") + "\n")
		}
	}
	return b.String()
}

// SkillInfos says which skills a version carries, without their text.
func SkillInfos(skills []SkillFiles) []run.SkillInfo {
	var out []run.SkillInfo
	for _, s := range skills {
		si := run.SkillInfo{Name: s.Name, Source: s.Source, Path: s.Path, Version: s.Version, Commit: s.Commit, Digest: s.Digest,
			OwnerVersion: s.OwnerVersion, Files: []run.SkillFileInfo{}}
		for _, f := range s.Files {
			si.Files = append(si.Files, run.SkillFileInfo{Path: f.Path, Bytes: len(f.Text)})
		}
		out = append(out, si)
	}
	return out
}

func prepareOf(p *Package, tr Transition) *run.PrepareSpec {
	if tr.Prepare == nil {
		return nil
	}
	return &run.PrepareSpec{Label: tr.Prepare.Label, Steps: tr.Prepare.Steps, Repair: tr.Prepare.Repair, Notes: p.TransitionNotes[tr.To],
		Questions: p.TransitionQuestions[tr.To]}
}

// prepareStart is the preparation among what a conversation may start: its words are those of the first one.
func prepareStart(p *Package) run.Start {
	out := run.Start{Scenario: run.PrepareAction}
	for _, tr := range p.Agent.Spec.Object.Transitions {
		if tr.Prepare != nil {
			var names []string
			for _, s := range tr.Prepare.Steps {
				names = append(names, p.Scenarios[s.Scenario].Spec.Object.Label)
			}
			out.Label = tr.Prepare.Label
			out.Description = "everything before \"" + tr.Label + "\" by itself, one after another: " + strings.Join(names, ", ")
			break
		}
	}
	return out
}

// modelParams are the parameters of the agent's model with those of the scenario over them.
func modelParams(agent, scenario map[string]any) map[string]any {
	if len(scenario) == 0 {
		return agent
	}
	out := maps.Clone(agent)
	if out == nil {
		out = map[string]any{}
	}
	maps.Copy(out, scenario)
	return out
}
