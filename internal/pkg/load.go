package pkg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template/parse"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	yaml "go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/render"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/schema"
	"github.com/charterhq/charter/schemas"
)

var (
	docSchemasOnce sync.Once
	docSchemas     map[string]*jsonschema.Schema
	docSchemasErr  error
)

// formatSchemas compiles the embedded schemas of agent, scenario, connection and integration files; all
// are added first, since an integration file refers to the agent schema.
func formatSchemas() (map[string]*jsonschema.Schema, error) {
	docSchemasOnce.Do(func() {
		c := jsonschema.NewCompiler()
		names := map[string]string{
			"Agent":       "agent.schema.json",
			"Scenario":    "scenario.schema.json",
			"Connection":  "connection.schema.json",
			"Integration": "integration.schema.json",
		}
		docSchemas = map[string]*jsonschema.Schema{}
		for _, file := range names {
			b, err := schemas.FS.ReadFile(file)
			if err != nil {
				docSchemasErr = err
				return
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
			if err != nil {
				docSchemasErr = fmt.Errorf("%s: %w", file, err)
				return
			}
			if err := c.AddResource("https://charter.dev/schemas/v1/"+file, doc); err != nil {
				docSchemasErr = err
				return
			}
		}
		for kind, file := range names {
			s, err := c.Compile("https://charter.dev/schemas/v1/" + file)
			if err != nil {
				docSchemasErr = fmt.Errorf("%s: %w", file, err)
				return
			}
			docSchemas[kind] = s
		}
	})
	return docSchemas, docSchemasErr
}

// Load reads a package directory, validates it and returns it with all problems found.
// A non-empty Problems means the package must not be applied. Fields the core does not execute are
// problems, required fields it does not enforce are p.Warnings (see Fields).
func Load(fsys fs.FS) (*Package, Problems) {
	var ps Problems
	p := &Package{Scenarios: map[string]*Scenario{}, Connections: map[string]*Connection{}}

	if !readDoc(fsys, "agent.yml", "Agent", &p.Agent, &ps) {
		loadLooseScenarios(fsys, &ps)
		return nil, ps
	}
	loadIntegrationFiles(fsys, p, &ps)
	loadSystems(fsys, p, &ps)
	a := p.Agent.Spec

	if b, err := fs.ReadFile(fsys, a.Persona); err != nil {
		ps.add(a.Persona, "persona file is missing")
	} else if strings.TrimSpace(string(b)) == "" {
		ps.add(a.Persona, "persona file is empty")
	} else {
		p.Persona = string(b)
	}

	for _, id := range a.Identities {
		if toolNames[strings.ToLower(id.System)] {
			ps.add("agent.yml", "identities: system %q is a tool name; name the logical system (chat, tracker), the installation maps it to a driver", id.System)
		}
	}

	agentTools := map[string][]string{}
	for _, t := range a.Tools {
		if t.Ref == ScriptRef {
			ps.add("agent.yml", "spec.tools: ref %s is reserved for package scripts: declare them in spec.functions", ScriptRef)
			continue
		}
		if t.Ref == CoreRef {
			ps.add("agent.yml", "spec.tools: ref %s is reserved for functions of the core: a scenario declares them with @", CoreRef)
			continue
		}
		agentTools[t.Ref] = t.Functions
	}
	if len(a.Functions) > 0 {
		names := []string{}
		for _, f := range a.Functions {
			names = append(names, f.Name)
		}
		agentTools[ScriptRef] = append(names, "*")
	}

	listed := map[string]bool{}
	for _, ref := range a.Scenarios {
		listed[ref.Name] = true
		if ref.From != "" {
			ps.add("agent.yml", "scenario %s: templates (from) are not supported yet", ref.Name)
			continue
		}
		s := loadScenario(fsys, ref.Name, agentTools, &ps)
		if s != nil {
			p.Scenarios[ref.Name] = s
		}
	}
	if entries, err := fs.ReadDir(fsys, "scenarios"); err == nil {
		for _, e := range entries {
			if e.IsDir() && !listed[e.Name()] {
				ps.add("scenarios/"+e.Name(), "scenario directory is not listed in agent.yml spec.scenarios")
			}
		}
	}

	if entries, err := fs.ReadDir(fsys, "connections"); err == nil {
		for _, e := range entries {
			if e.IsDir() || path.Ext(e.Name()) != ".yml" {
				continue
			}
			file := "connections/" + e.Name()
			var c Connection
			if !readDoc(fsys, file, "Connection", &c, &ps) {
				continue
			}
			if c.Spec.Agent.Name != p.Agent.Metadata.Name {
				ps.add(file, "connection is for agent %q, package is %q", c.Spec.Agent.Name, p.Agent.Metadata.Name)
			}
			for _, sc := range c.Spec.Scenarios {
				if !listed[sc] {
					ps.add(file, "scenario %q is not in the agent", sc)
				}
			}
			checkConnectionTriggers(file, &c, p.Scenarios, &ps)
			checkEventMaps(file, &c, p.Scenarios, &ps, &p.Warnings)
			if _, dup := p.Connections[c.Metadata.Name]; dup {
				ps.add(file, "duplicate connection name %q", c.Metadata.Name)
			}
			c.File = file
			p.Connections[c.Metadata.Name] = &c
		}
	}

	loadKnowledge(fsys, p, &ps)
	loadObject(fsys, p, &ps)
	checkRefKeys(p, &ps)
	checkRunTriggers(p, &ps)
	checkOutcomes(p, &ps, &p.Warnings)
	checkParams(p, &ps)
	checkSupport(p, &ps, &p.Warnings)

	sort.SliceStable(ps, func(i, j int) bool { return ps[i].File < ps[j].File })
	if len(ps) > 0 {
		return p, ps
	}
	return p, nil
}

// loadLooseScenarios adds the problems of the scenarios next to an agent.yml that does not load, so that one
// reading names the mistakes of all of them. What a scenario takes from the agent stays unchecked.
func loadLooseScenarios(fsys fs.FS, ps *Problems) {
	if _, err := fs.Stat(fsys, "agent.yml"); err != nil {
		return // not a package at all
	}
	entries, err := fs.ReadDir(fsys, "scenarios")
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			loadScenario(fsys, e.Name(), nil, ps)
		}
	}
	sort.SliceStable(*ps, func(i, j int) bool { return (*ps)[i].File < (*ps)[j].File })
}

// loadScenario reads one scenario. agentTools are the functions agent.yml declares by tool; nil – they are not
// known, and what the scenario calls is not checked against them.
func loadScenario(fsys fs.FS, name string, agentTools map[string][]string, ps *Problems) *Scenario {
	dir := "scenarios/" + name
	file := dir + "/scenario.yml"
	var s Scenario
	if !readDoc(fsys, file, "Scenario", &s, ps) {
		return nil
	}
	if s.Metadata.Name != name {
		ps.add(file, "metadata.name %q does not match the directory %q", s.Metadata.Name, name)
	}
	sp := s.Spec

	if b, err := fs.ReadFile(fsys, path.Join(dir, sp.Instructions)); err != nil {
		ps.add(path.Join(dir, sp.Instructions), "instructions file is missing")
	} else if strings.TrimSpace(string(b)) == "" {
		ps.add(path.Join(dir, sp.Instructions), "instructions file is empty")
	} else {
		s.Instructions = string(b)
	}
	s.InputSchema = readSchema(fsys, path.Join(dir, sp.InputSchema), ps)
	s.OutputSchema = readSchema(fsys, path.Join(dir, sp.OutputSchema), ps)
	if sp.Response != nil {
		tf := path.Join(dir, sp.Response.Template)
		if b, err := fs.ReadFile(fsys, tf); err != nil {
			ps.add(tf, "response template is missing")
		} else if _, err := render.Parse(tf, string(b)); err != nil {
			ps.add(tf, "response template does not parse: %v", err)
		} else {
			s.Template = string(b)
		}
	}

	loadChecks(fsys, dir, &s, ps)

	for _, t := range sp.Triggers {
		if toolNames[strings.ToLower(t.Source)] {
			ps.add(file, "trigger source %q is a tool name; name the logical source (alerts, tickets), the connection binds it", t.Source)
		}
		switch {
		case t.Type == "schedule" && t.Schedule == "":
			ps.add(file, "trigger %s: type schedule needs a schedule (cron)", t.Source)
		case t.Type != "schedule" && t.Schedule != "":
			ps.add(file, "trigger %s: schedule is only meaningful for type schedule", t.Source)
		case t.Schedule != "":
			if _, err := run.ParseSchedule(t.Schedule, time.UTC); err != nil {
				ps.add(file, "trigger %s: schedule %q: %v", t.Source, t.Schedule, err)
			}
		}
	}

	if sp.Level == 1 && len(sp.Tools) > 0 {
		ps.add(file, "level 1 is a single model call over prepared input and cannot use tools")
	}
	for _, t := range sp.Tools {
		if strings.HasPrefix(t, "@") {
			if !slices.Contains(run.Builtins, t) {
				ps.add(file, "tool %q: the core has no such built-in function (%s)", t, strings.Join(run.Builtins, ", "))
			}
			if t == run.BuiltinLinks && !slices.ContainsFunc(sp.Triggers, func(t Trigger) bool { return t.Type == "message" }) {
				ps.add(file, "tool %q reads what a person sends in a conversation: it needs a message trigger", t)
			}
			continue
		}
		if agentTools == nil {
			continue
		}
		ref, fn, _ := strings.Cut(t, ".")
		fns, ok := agentTools[ref]
		if !ok {
			ps.add(file, "tool %q is not declared in agent.yml spec.tools", t)
			continue
		}
		if fn != "" && len(fns) > 0 && !slices.Contains(fns, fn) {
			ps.add(file, "function %q of tool %q is not allowed in agent.yml", fn, ref)
		}
	}
	switch {
	case sp.Autonomy == "act" && sp.Action == "":
		ps.add(file, "autonomy act needs spec.action: the tool function that performs the action")
	case sp.Autonomy != "act" && sp.Action != "":
		ps.add(file, "spec.action is only meaningful for autonomy act")
	case strings.HasPrefix(sp.Action, ScriptRef+"."):
		ps.add(file, "action %q: a package script only reads, it is no action", sp.Action)
	case sp.Action != "" && agentTools != nil:
		ref, fn, _ := strings.Cut(sp.Action, ".")
		if fns, ok := agentTools[ref]; !ok {
			ps.add(file, "action %q: tool %q is not declared in agent.yml spec.tools", sp.Action, ref)
		} else if len(fns) > 0 && !slices.Contains(fns, fn) {
			ps.add(file, "action %q: function %q of tool %q is not allowed in agent.yml", sp.Action, fn, ref)
		}
	}
	if sp.ActionInput != "" {
		if sp.Action == "" {
			ps.add(file, "action_input is only meaningful with spec.action")
		} else if !schemaHasProperty(s.OutputSchema, sp.ActionInput) {
			ps.add(file, "action_input %q is not a property of the output schema", sp.ActionInput)
		}
	}
	if sp.Approval != nil && sp.Approval.Required && sp.Autonomy != "act" {
		ps.add(file, "approval is only meaningful for autonomy act")
	}

	s.Cases = loadCases(fsys, path.Join(dir, sp.Eval), s.InputSchema, sp.Params, ps)
	if len(s.Cases) == 0 {
		ps.add(path.Join(dir, sp.Eval), "evaluation set has no cases (cases/*.yml)")
	}
	s.EvalCases = len(s.Cases)
	return &s
}

// loadObject reads the state schema and the opener of an agent with memory: object.
func loadObject(fsys fs.FS, p *Package, ps *Problems) {
	a := p.Agent.Spec
	if a.Memory != "object" {
		for _, name := range sortedKeys(p.Scenarios) {
			if slices.Contains(p.Scenarios[name].Spec.Tools, run.BuiltinLinks) {
				ps.add("agent.yml", "%s declares %s: it keeps what it reads with an object, memory: object", name, run.BuiltinLinks)
			}
		}
	}
	switch {
	case a.Memory == "object" && a.Object == nil:
		ps.add("agent.yml", "memory: object needs spec.object: the schema of the object state")
		return
	case a.Memory != "object" && a.Object != nil:
		ps.add("agent.yml", "spec.object is only meaningful with memory: object")
		return
	case a.Object == nil:
		for name, s := range p.Scenarios {
			switch {
			case slices.ContainsFunc(s.Spec.Triggers, func(t Trigger) bool { return t.Type == "object" }):
				ps.add("scenarios/"+name+"/scenario.yml", "a trigger of type object needs memory: object")
			case s.Spec.Object != nil:
				ps.add("scenarios/"+name+"/scenario.yml", "spec.object needs memory: object and spec.object of the agent")
			}
		}
		return
	}
	o := a.Object
	if b, err := fs.ReadFile(fsys, o.Schema); err != nil {
		ps.add(o.Schema, "object schema file is missing")
	} else {
		for _, problem := range object.CheckSchema(b) {
			ps.add(o.Schema, "%s", problem)
		}
		p.ObjectSchema = json.RawMessage(b)
	}
	if o.Opener != "" {
		if b, err := fs.ReadFile(fsys, o.Opener); err != nil {
			ps.add(o.Opener, "opener template is missing")
		} else if _, err := object.ParseOpener(o.Opener, string(b)); err != nil {
			ps.add(o.Opener, "opener template does not parse: %v", err)
		} else {
			p.ObjectOpener = string(b)
		}
	}
	seen := map[string]bool{}
	for _, st := range o.Stages {
		if seen[st.ID] {
			ps.add("agent.yml", "spec.object.stages: duplicate stage %q", st.ID)
		}
		seen[st.ID] = true
	}
	checkTransitions(fsys, p, seen, ps)
	checkViews(fsys, p, ps)
	checkObjectScenarios(fsys, p, ps)
}

// checkObjectScenarios: a scenario a person starts over an object has a label; a scenario of an event
// or a call may work on the object its key names (spec 017); both read and write fields of the state.
// A message or a schedule brings no key, so a scenario they start has no spec.object.
func checkObjectScenarios(fsys fs.FS, p *Package, ps *Problems) {
	fields, err := object.Fields(p.ObjectSchema)
	if err != nil {
		return // the schema problem is already reported
	}
	known := map[string]bool{}
	for _, f := range fields {
		known[f.Name] = true
	}
	for name, s := range p.Scenarios {
		file := "scenarios/" + name + "/scenario.yml"
		has := func(types ...string) bool {
			return slices.ContainsFunc(s.Spec.Triggers, func(t Trigger) bool { return slices.Contains(types, t.Type) })
		}
		if len(s.Spec.Starts) > 0 {
			if !has("message") {
				ps.add(file, "spec.starts is for a scenario a message starts")
			}
			if !run.ObjectRoot(s.OutputSchema) {
				ps.add(file, "spec.starts needs an output that is an object: the model names there what to start")
			}
			for _, to := range s.Spec.Starts {
				if to == run.PrepareAction {
					if !slices.ContainsFunc(p.Agent.Spec.Object.Transitions, func(t Transition) bool { return t.Prepare != nil }) {
						ps.add(file, "spec.starts: %s needs a transition with prepare", to)
					}
					continue
				}
				t := p.Scenarios[to]
				if t == nil || !slices.ContainsFunc(t.Spec.Triggers, func(t Trigger) bool { return t.Type == "object" }) {
					ps.add(file, "spec.starts: %q is not a scenario of this agent with a trigger of type object", to)
				} else if t.Spec.Action != "" {
					ps.add(file, "spec.starts: %q has an action: people start it", to)
				}
			}
		}
		started := has("object")
		switch o := s.Spec.Object; {
		case started && o == nil:
			ps.add(file, "a trigger of type object needs spec.object with its label")
			continue
		case o == nil:
			continue
		case has("message", "schedule"):
			ps.add(file, "spec.object is not for a scenario a message or a schedule starts: they name no object")
			continue
		case !started && !has("event", "call", "run"):
			ps.add(file, "spec.object needs a trigger of type object, event, call or run")
			continue
		case started && o.Label == "":
			ps.add(file, "a trigger of type object needs spec.object with its label")
		case !started && (o.Label != "" || o.Checks != ""):
			ps.add(file, "spec.object: label and checks are for a trigger of type object")
		}
		for _, f := range append(slices.Clone(s.Spec.Object.Reads), s.Spec.Object.Writes...) {
			if !known[f] {
				ps.add(file, "spec.object: %q is not a field of the object state", f)
			}
		}
		if c := s.Spec.Object.Checks; c != "" {
			at := path.Join("scenarios", name, c)
			b, err := fs.ReadFile(fsys, at)
			if err != nil {
				ps.add(at, "checks template is missing")
				continue
			}
			if _, err := object.ParseView(at, string(b)); err != nil {
				ps.add(at, "checks template does not parse: %v", err)
				continue
			}
			s.ObjectChecks = string(b)
		}
	}
}

// checkViews: a view has a unique id, a title and a template that parses.
func checkViews(fsys fs.FS, p *Package, ps *Problems) {
	ids := map[string]bool{}
	for i, v := range p.Agent.Spec.Object.Views {
		at := fmt.Sprintf("spec.object.views[%d]", i)
		switch {
		case v.ID == "":
			ps.add("agent.yml", "%s: id is empty", at)
			continue
		case ids[v.ID]:
			ps.add("agent.yml", "%s: duplicate view %q", at, v.ID)
			continue
		case v.Title == "":
			ps.add("agent.yml", "%s: title is empty", at)
		}
		ids[v.ID] = true
		if v.Template == "" {
			ps.add("agent.yml", "%s: template is empty", at)
			continue
		}
		b, err := fs.ReadFile(fsys, v.Template)
		if err != nil {
			ps.add(v.Template, "view template is missing")
			continue
		}
		if _, err := object.ParseView(v.Template, string(b)); err != nil {
			ps.add(v.Template, "view template does not parse: %v", err)
			continue
		}
		if p.ViewTemplates == nil {
			p.ViewTemplates = map[string]string{}
		}
		p.ViewTemplates[v.ID] = string(b)
	}
}

// checkTransitions: a transition joins two stages, at most one leads into a stage, its action is a
// declared tool function, its parameters template parses, its approvers are roles of an object.
func checkTransitions(fsys fs.FS, p *Package, stages map[string]bool, ps *Problems) {
	a := p.Agent.Spec
	agentTools := map[string][]string{}
	for _, t := range a.Tools {
		agentTools[t.Ref] = t.Functions
	}
	into := map[string]bool{}
	for i, tr := range a.Object.Transitions {
		at := fmt.Sprintf("spec.object.transitions[%d]", i)
		switch {
		case !stages[tr.From]:
			ps.add("agent.yml", "%s: from %q is not a stage", at, tr.From)
		case !stages[tr.To]:
			ps.add("agent.yml", "%s: to %q is not a stage", at, tr.To)
		case tr.From == tr.To:
			ps.add("agent.yml", "%s: from and to are the same stage", at)
		case into[tr.To]:
			ps.add("agent.yml", "%s: another transition already leads to %q", at, tr.To)
		}
		into[tr.To] = true
		if tr.On != "" && (tr.On != "message" || tr.Action != "" || tr.Requires != "" || tr.Checks != "") {
			ps.add("agent.yml", "%s: on is message, for a transition without action, requires and checks", at)
		}
		if tr.Requires != "" && tr.Requires != "complete" {
			ps.add("agent.yml", "%s: requires %q is unknown (complete)", at, tr.Requires)
		}
		for _, r := range tr.Approvers {
			if r != "owner" && r != "member" {
				ps.add("agent.yml", "%s: approver %q is not a role of an object (owner, member)", at, r)
			}
		}
		if tr.Timeout != "" {
			if _, err := time.ParseDuration(tr.Timeout); err != nil {
				ps.add("agent.yml", "%s: timeout %q is not a duration", at, tr.Timeout)
			}
		}
		if tr.Action == "" {
			// a move people make: nothing to prepare, confirm or keep
			if tr.Params != "" || tr.ResultArtifacts != "" || len(tr.Approvers) > 0 || tr.Timeout != "" || tr.Outcome != "" {
				ps.add("agent.yml", "%s: a transition without an action is a move people make: params, result_artifacts, approvers, timeout and outcome go with an action", at)
			}
		} else if !transitionAction(fsys, p, tr, at, agentTools, ps) {
			continue
		}
		if tr.Prepare != nil {
			checkPrepare(fsys, p, tr, at, ps)
		}
		if tr.Checks == "" {
			continue
		}
		cb, err := fs.ReadFile(fsys, tr.Checks)
		if err != nil {
			ps.add(tr.Checks, "transition checks template is missing")
			continue
		}
		if _, err := object.ParseView(tr.Checks, string(cb)); err != nil {
			ps.add(tr.Checks, "transition checks template does not parse: %v", err)
			continue
		}
		if p.TransitionChecks == nil {
			p.TransitionChecks = map[string]string{}
		}
		p.TransitionChecks[tr.To] = string(cb)
	}
}

// checkPrepare: the preparation has a label, its steps are scenarios people may start over the object, each
// once, the repair is one of them, and the checks say when it is over.
func checkPrepare(fsys fs.FS, p *Package, tr Transition, at string, ps *Problems) {
	pr := tr.Prepare
	if pr.Label == "" {
		ps.add("agent.yml", "%s: prepare needs a label", at)
	}
	if tr.Checks == "" {
		ps.add("agent.yml", "%s: prepare needs checks: they say when the transition is ready", at)
	}
	if len(pr.Steps) == 0 {
		ps.add("agent.yml", "%s: prepare needs steps", at)
	}
	seen := map[string]bool{}
	for _, st := range pr.Steps {
		s := p.Scenarios[st.Scenario]
		switch {
		case s == nil || s.Spec.Object == nil || !slices.ContainsFunc(s.Spec.Triggers, func(t Trigger) bool { return t.Type == "object" }):
			ps.add("agent.yml", "%s: prepare: %q is not a scenario of this agent with a trigger of type object", at, st.Scenario)
		case s.Spec.Action != "":
			ps.add("agent.yml", "%s: prepare: %q has an action: people start it", at, st.Scenario)
		case seen[st.Scenario]:
			ps.add("agent.yml", "%s: prepare: %q is there twice", at, st.Scenario)
		case st.Label == "":
			ps.add("agent.yml", "%s: prepare: %q needs a label", at, st.Scenario)
		}
		seen[st.Scenario] = true
	}
	if slices.ContainsFunc(pr.Steps, func(s run.PrepareStep) bool { return s.Once && s.Scenario == pr.Repair }) {
		ps.add("agent.yml", "%s: prepare: repair %q runs once: a repair runs again", at, pr.Repair)
	}
	if pr.Repair != "" && !seen[pr.Repair] {
		ps.add("agent.yml", "%s: prepare: repair %q is not one of the steps", at, pr.Repair)
	}
	if text, ok := prepareTemplate(fsys, pr.Notes, "notes", ps); ok {
		if p.TransitionNotes == nil {
			p.TransitionNotes = map[string]string{}
		}
		p.TransitionNotes[tr.To] = text
	}
	if text, ok := prepareTemplate(fsys, pr.Questions, "questions", ps); ok {
		// over an object with nothing in it: a comma too many shows before anybody is asked
		if out, err := object.RenderView(pr.Questions, text, object.ParamsData{}); err == nil {
			if err := run.CheckQuestions(out); err != nil {
				ps.add(pr.Questions, "%v", err)
			}
		}
		if p.TransitionQuestions == nil {
			p.TransitionQuestions = map[string]string{}
		}
		p.TransitionQuestions[tr.To] = text
	}
}

// prepareTemplate reads a template of a preparation; false – it names none, or it does not parse.
func prepareTemplate(fsys fs.FS, path, what string, ps *Problems) (string, bool) {
	if path == "" {
		return "", false
	}
	b, err := fs.ReadFile(fsys, path)
	if err != nil {
		ps.add(path, "%s template is missing", what)
		return "", false
	}
	if _, err := object.ParseView(path, string(b)); err != nil {
		ps.add(path, "%s template does not parse: %v", what, err)
		return "", false
	}
	return string(b), true
}

// transitionAction checks the action of a transition and reads its parameters; false – a problem that
// keeps its checks from being read.
func transitionAction(fsys fs.FS, p *Package, tr Transition, at string, agentTools map[string][]string, ps *Problems) bool {
	ref, fn, _ := strings.Cut(tr.Action, ".")
	if tr.Action == run.ActionPublish {
		// a built-in action of the core: it publishes the files of the object, no tool calls it
	} else if fns, ok := agentTools[ref]; !ok {
		ps.add("agent.yml", "%s: action %q is not a tool declared in spec.tools", at, tr.Action)
	} else if len(fns) > 0 && !slices.Contains(fns, fn) {
		ps.add("agent.yml", "%s: function %q of tool %q is not allowed in spec.tools", at, fn, ref)
	}
	if tr.Params == "" {
		ps.add("agent.yml", "%s: params needs the template of the action's parameters", at)
		return false
	}
	b, err := fs.ReadFile(fsys, tr.Params)
	if err != nil {
		ps.add(tr.Params, "transition params template is missing")
		return false
	}
	if _, err := object.ParseParams(tr.Params, string(b)); err != nil {
		ps.add(tr.Params, "transition params template does not parse: %v", err)
		return false
	}
	if p.TransitionParams == nil {
		p.TransitionParams = map[string]string{}
	}
	p.TransitionParams[tr.To] = string(b)
	return true
}

// checkConnectionTriggers: every trigger of a connection binds a source of a scenario the connection
// enables, receiver goes with event sources, schedule and input with schedule sources.
func checkConnectionTriggers(file string, c *Connection, scenarios map[string]*Scenario, ps *Problems) {
	kinds := map[string]map[string]bool{}      // source -> trigger types
	byType := map[string]map[string][]string{} // source -> type -> scenarios
	for _, sn := range c.Spec.Scenarios {
		s := scenarios[sn]
		if s == nil {
			continue
		}
		for _, t := range s.Spec.Triggers {
			if kinds[t.Source] == nil {
				kinds[t.Source] = map[string]bool{}
				byType[t.Source] = map[string][]string{}
			}
			kinds[t.Source][t.Type] = true
			byType[t.Source][t.Type] = append(byType[t.Source][t.Type], sn)
		}
	}
	srcs := make([]string, 0, len(c.Spec.Triggers))
	for src := range c.Spec.Triggers {
		srcs = append(srcs, src)
	}
	sort.Strings(srcs)
	for _, src := range srcs {
		t := c.Spec.Triggers[src]
		k := kinds[src]
		if k == nil {
			ps.add(file, "trigger %q is not a source of the scenarios this connection enables", src)
			continue
		}
		switch {
		case t.Receiver == "" || k["event"]:
		case k["message"] && t.Receiver != run.ReceiverWeb:
			ps.add(file, "trigger %q: a message source takes receiver %s (the core API) or none (channel drivers)", src, run.ReceiverWeb)
		case !k["message"]:
			ps.add(file, "trigger %q: receiver is only meaningful for event and message sources", src)
		}
		if (t.Schedule != "" || t.Input != nil) && !k["schedule"] {
			ps.add(file, "trigger %q: schedule and input are only meaningful for schedule sources", src)
		}
		if t.Schedule != "" {
			if _, err := run.ParseSchedule(t.Schedule, time.UTC); err != nil {
				ps.add(file, "trigger %q: schedule %q: %v", src, t.Schedule, err)
			}
		}
		for _, sn := range byType[src]["schedule"] {
			checkScheduleInput(file, src, sn, t.Input, scenarios[sn].InputSchema, ps)
		}
		if (len(t.Users) > 0 || len(t.Channels) > 0) && !k["message"] {
			ps.add(file, "trigger %q: users and channels are only meaningful for message sources", src)
		}
		if len(t.Groups) > 0 && (!k["message"] || t.Receiver != run.ReceiverWeb) {
			ps.add(file, "trigger %q: groups are only meaningful for message sources with receiver %s (people of the UI)", src, run.ReceiverWeb)
		}
		if k["message"] && len(byType[src]["message"]) > 1 {
			ps.add(file, "trigger %q: a message source must start one scenario, it starts %v", src, byType[src]["message"])
		}
	}
}

// checkScheduleInput: nobody but the connection fills the input of a scheduled run, so an input the schema
// refuses would fail every run. Without input the run gets an empty object.
func checkScheduleInput(file, src, scenario string, input map[string]any, inputSchema json.RawMessage, ps *Problems) {
	if len(inputSchema) == 0 {
		return
	}
	b := []byte(`{}`)
	if len(input) > 0 {
		var err error
		if b, err = json.Marshal(input); err != nil {
			ps.add(file, "trigger %q: input: %v", src, err)
			return
		}
	}
	for _, msg := range schema.Check(inputSchema, b) {
		ps.add(file, "trigger %q: the input of the schedule does not match input_schema of scenario %s: %s (a schedule brings only the input written here; what the agent reads by tools is not input)", src, scenario, msg)
	}
}

// schemaHasProperty reports whether an object schema declares the property at the top level.
func schemaHasProperty(schema json.RawMessage, name string) bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return false
	}
	_, ok := s.Properties[name]
	return ok
}

// readDoc parses a YAML document, validates it against the format schema and decodes it into out.
func readDoc(fsys fs.FS, file, kind string, out any, ps *Problems) bool {
	b, err := fs.ReadFile(fsys, file)
	if err != nil {
		ps.add(file, "file is missing")
		return false
	}
	var raw any
	if err := yaml.Unmarshal(b, &raw); err != nil {
		ps.add(file, "not valid YAML: %v", err)
		return false
	}
	j, err := json.Marshal(raw)
	if err != nil {
		ps.add(file, "cannot convert to JSON: %v", err)
		return false
	}
	sch, err := formatSchemas()
	if err != nil {
		ps.add(file, "format schemas: %v", err)
		return false
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
	if err != nil {
		ps.add(file, "%v", err)
		return false
	}
	if err := sch[kind].Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			for _, line := range schema.Leaves(ve) {
				ps.add(file, "%s%s", line, quoteHint(line))
			}
		} else {
			ps.add(file, "%v", err)
		}
		return false
	}
	if err := json.Unmarshal(j, out); err != nil {
		ps.add(file, "decode: %v", err)
		return false
	}
	return true
}

// quoteHint says how a text in YAML became something else: false, 2 and an empty value are no texts without
// quotes, and a colon with a space makes a map of one.
func quoteHint(line string) string {
	if !strings.HasSuffix(line, ", want string") {
		return ""
	}
	for _, got := range []string{"boolean", "number", "null", "object"} {
		if strings.HasSuffix(line, "got "+got+", want string") {
			return " (put the text in double quotes)"
		}
	}
	return ""
}

// readSchema reads a JSON Schema file of a scenario and checks that it compiles.
func readSchema(fsys fs.FS, file string, ps *Problems) json.RawMessage {
	b, err := fs.ReadFile(fsys, file)
	if err != nil {
		ps.add(file, "schema file is missing")
		return nil
	}
	if _, err := schema.Compile(b); err != nil {
		ps.add(file, "not a valid JSON Schema: %v", err)
		return nil
	}
	return json.RawMessage(b)
}

// toolNames are tools a package must not name: it says what, the installation says with what.
var toolNames = map[string]bool{
	"mattermost": true, "slack": true, "telegram": true, "teams": true, "discord": true,
	"jira": true, "youtrack": true, "gitlab": true, "github": true, "confluence": true,
	"alertmanager": true, "prometheus": true, "grafana": true, "sentry": true,
	"kestra": true, "airflow": true, "n8n": true, "bifrost": true, "librefang": true,
}

// loadChecks reads the templates of the checks of the result and of the drawn action fields: they
// must exist and parse, and the counted array and its field must be in the output schema.
func loadChecks(fsys fs.FS, dir string, s *Scenario, ps *Problems) {
	read := func(file, what string) (string, bool) {
		tf := path.Join(dir, file)
		b, err := fs.ReadFile(fsys, tf)
		if err != nil {
			ps.add(tf, "%s template is missing", what)
			return "", false
		}
		if _, err := render.Parse(tf, string(b)); err != nil {
			ps.add(tf, "%s template does not parse: %v", what, err)
			return "", false
		}
		if render.UsesThread(string(b)) {
			ps.add(tf, "%s template: thread is allowed only in the response template", what)
		}
		return string(b), true
	}
	file := dir + "/scenario.yml"
	if c := s.Spec.Checks; c != nil {
		if text, ok := read(c.Template, "checks"); ok {
			s.ChecksText = text
			for _, msg := range quoteSources(text, s.Spec.Tools) {
				ps.add(path.Join(dir, c.Template), "%s", msg)
			}
		}
		if n := c.Count; n != nil && s.OutputSchema != nil {
			if !schemaHasItemField(s.OutputSchema, n.Items, n.By) {
				ps.add(file, "checks.count: %s is not a top-level array of objects with the field %s in the output schema", n.Items, n.By)
			}
		}
	}
	seen := map[string]bool{}
	for _, a := range s.Spec.ActionRender {
		if seen[a.Field] {
			ps.add(file, "action_render: field %s is drawn twice", a.Field)
			continue
		}
		seen[a.Field] = true
		if text, ok := read(a.Template, "action_render "+a.Field); ok {
			if s.ActionTexts == nil {
				s.ActionTexts = map[string]string{}
			}
			s.ActionTexts[a.Field] = text
		}
	}
	if len(s.Spec.ActionRender) > 0 && s.Spec.Action == "" {
		ps.add(file, "action_render draws fields of an action, the scenario has none")
	}
}

// schemaHasItemField says whether the schema has a top-level array field whose items have the field.
func schemaHasItemField(schema json.RawMessage, items, field string) bool {
	var s struct {
		Properties map[string]struct {
			Type  any `json:"type"`
			Items *struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return false
	}
	p, ok := s.Properties[items]
	if !ok || p.Items == nil {
		return false
	}
	_, ok = p.Items.Properties[field]
	return ok
}

// quoteSources checks the sources the quote and source functions of a checks template name: strings
// the scenario knows – "input", "knowledge" or one of its tools.
func quoteSources(text string, tools []string) []string {
	t, err := render.Parse("checks", text)
	if err != nil || t.Tree == nil {
		return nil
	}
	known := func(fn string) bool {
		ref, _, _ := strings.Cut(fn, ".")
		for _, tl := range tools {
			if tl == fn || tl == ref || tl == ref+".*" {
				return true
			}
		}
		return false
	}
	var out []string
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		switch x := n.(type) {
		case *parse.ListNode:
			if x == nil {
				return
			}
			for _, c := range x.Nodes {
				walk(c)
			}
		case *parse.ActionNode:
			walk(x.Pipe)
		case *parse.PipeNode:
			if x == nil {
				return
			}
			for _, c := range x.Cmds {
				walk(c)
			}
		case *parse.IfNode:
			walk(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		case *parse.RangeNode:
			walk(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		case *parse.WithNode:
			walk(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		case *parse.TemplateNode:
			walk(x.Pipe)
		case *parse.CommandNode:
			if len(x.Args) > 0 {
				if id, ok := x.Args[0].(*parse.IdentifierNode); ok {
					switch id.Ident {
					case "quote":
						for _, a := range x.Args[min(2, len(x.Args)):] {
							switch v := a.(type) {
							case *parse.StringNode:
								if v.Text != "input" && v.Text != "knowledge" && !known(v.Text) {
									out = append(out, fmt.Sprintf("quote: %q is not \"input\", \"knowledge\" or a tool of the scenario", v.Text))
								}
							case *parse.PipeNode:
							default:
								out = append(out, fmt.Sprintf("quote: a source is a string or (source ...), not %s", a))
							}
						}
					case "source":
						if len(x.Args) < 2 {
							break
						}
						if v, ok := x.Args[1].(*parse.StringNode); !ok {
							out = append(out, fmt.Sprintf("source: the function is a string, not %s", x.Args[1]))
						} else if !known(v.Text) {
							out = append(out, fmt.Sprintf("source: %q is not a tool of the scenario", v.Text))
						}
					}
				}
			}
			for _, a := range x.Args {
				walk(a)
			}
		}
	}
	walk(t.Tree.Root)
	return out
}

// checkRefKeys: x-charter-ref belongs to an argument of a function script only (spec 017); in the
// schemas of a scenario or of the object it would mean nothing.
func checkRefKeys(p *Package, ps *Problems) {
	has := func(b json.RawMessage) bool {
		var v any
		return json.Unmarshal(b, &v) == nil && hasKey(v, "x-charter-ref")
	}
	for _, name := range sortedKeys(p.Scenarios) {
		s := p.Scenarios[name]
		if has(s.InputSchema) || has(s.OutputSchema) {
			ps.add("scenarios/"+name+"/scenario.yml", "x-charter-ref is for an argument of a function script only")
		}
	}
	if has(p.ObjectSchema) {
		ps.add("agent.yml", "spec.object.schema: x-charter-ref is for an argument of a function script only")
	}
}

// checkRunTriggers: a trigger of type run names another scenario of the agent, a chain of them does not
// come back to itself, and a connection does not bind it – the core starts it.
func checkRunTriggers(p *Package, ps *Problems) {
	after := map[string][]string{} // scenario -> the scenarios it starts after
	for name, s := range p.Scenarios {
		for _, t := range s.Spec.Triggers {
			if t.Type != run.TriggerRun {
				continue
			}
			if p.Scenarios[t.Source] == nil {
				ps.add("scenarios/"+name+"/scenario.yml", "trigger %s: type run names a scenario of the agent in source", t.Source)
				continue
			}
			after[name] = append(after[name], t.Source)
		}
	}
	for name := range after {
		seen, todo := map[string]bool{}, slices.Clone(after[name])
		for len(todo) > 0 {
			n := todo[0]
			todo = todo[1:]
			if n == name {
				ps.add("scenarios/"+name+"/scenario.yml", "triggers of type run make a circle: %s starts after itself", name)
				break
			}
			if !seen[n] {
				seen[n] = true
				todo = append(todo, after[n]...)
			}
		}
	}
	for _, c := range p.Connections {
		for _, sn := range c.Spec.Scenarios {
			for _, src := range after[sn] {
				if !slices.Contains(c.Spec.Scenarios, src) {
					ps.add(c.File, "scenario %s starts after %s, which this connection does not enable", sn, src)
				}
			}
		}
	}
}
