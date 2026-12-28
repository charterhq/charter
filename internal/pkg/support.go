package pkg

import (
	"fmt"
	"sort"
	"strings"
)

// Support says what the core does with a field of the v1 format.
//
// The format is ahead of the core: a field the core does not execute must not pass
// validation silently, or an agent behaves differently from its card. Fields are therefore one of:
type Support string

const (
	// Executed: the core does what the field says.
	Executed Support = "executed"
	// Described: the field is for people and review, the core keeps it in the card and acts on nothing.
	Described Support = "described"
	// Unenforced: the format requires the field, the core does not enforce it yet. Validation warns.
	Unenforced Support = "unenforced"
	// Unsupported: the core does not execute the field. A package that sets it is not applied.
	Unsupported Support = "unsupported"
)

// FieldSupport is one row of the support matrix.
type FieldSupport struct {
	Kind    string  // Agent, Scenario, Connection
	Path    string  // field path in the document, values after "=" (memory=object)
	Support Support // what the core does
	Note    string
}

// Fields is the support matrix of this core. A new field of the format is added here with its support;
// TestFieldsCoverFormat fails while a field of the package types is missing.
var Fields = []FieldSupport{
	{"Agent", "metadata.name", Executed, ""},
	{"Agent", "metadata.team", Executed, "journal"},
	{"Agent", "metadata.owner", Executed, "journal"},
	{"Agent", "metadata.version", Executed, "a published version is immutable by its source files"},
	{"Agent", "metadata.status", Described, "connection status decides how runs go; draft, shadow or retired with an active connection is a problem"},
	{"Agent", "spec.description", Described, ""},
	{"Agent", "spec.goals", Described, ""},
	{"Agent", "spec.duties", Described, ""},
	{"Agent", "spec.not_duties", Described, ""},
	{"Agent", "spec.persona", Executed, "goes to the model before the scenario instructions"},
	{"Agent", "spec.persona_includes", Unsupported, "not read"},
	{"Agent", "spec.model.class", Executed, ""},
	{"Agent", "spec.model.params", Executed, ""},
	{"Agent", "spec.data_classes", Unenforced, "no model provider choice or masking by data class"},
	{"Agent", "spec.identities", Executed, ""},
	{"Agent", "spec.tools", Executed, "MCP servers of the integrations registry; access decides what the model and the action may call"},
	{"Agent", "spec.skills", Executed, "folders of the package go to the model as instructions, within the knowledge limit"},
	{"Agent", "spec.skills.source", Executed, "the core fetches the folder of a skill source at the tag when the package is published"},
	{"Agent", "spec.functions", Executed, "package scripts: a runner of the installation runs them in a sandbox when the model calls script.<name>"},
	{"Agent", "spec.functions.script", Executed, "the folder of the script is copied into the version when the package is published"},
	{"Agent", "spec.functions.limits", Executed, "time, CPU, memory and output of a call, within the ceilings of the installation"},
	{"Agent", "spec.functions.endpoints", Executed, "HTTP endpoints of the installation the script reads through the core"},
	{"Agent", "spec.functions.integration", Unenforced, "checked against spec.integrations; the core does not read through an integration yet"},
	{"Agent", "spec.integrations", Unenforced, "systems read with an access the owner enters: checked when the package loads; no access and no reading through the core yet"},
	{"Agent", "spec.knowledge.builtin=catalog", Executed, "the core writes what the installation can run when the model step starts"},
	{"Agent", "spec.knowledge.path", Executed, "files under knowledge/ go into the model context, 256 KiB per agent"},
	{"Agent", "spec.budgets.timeout", Unenforced, "a step is limited by the core step timeout, not by the run budget"},
	{"Agent", "spec.budgets.max_steps", Executed, "model turns per run"},
	{"Agent", "spec.budgets.max_tool_calls", Executed, "tool calls per run"},
	{"Agent", "spec.budgets.max_tokens_per_run", Executed, "tokens of a run, of input and output: near the limit the model answers from what it has, past it the run stops"},
	{"Agent", "spec.budgets.max_cost_per_run", Unsupported, "cost is logged, a run is not stopped by it"},
	{"Agent", "spec.budgets.max_runs_per_day", Unenforced, "not counted"},
	{"Agent", "spec.budgets.concurrency", Unenforced, "not limited"},
	{"Agent", "spec.memory=none", Executed, ""},
	{"Agent", "spec.memory=thread", Executed, "conversation history goes into the input"},
	{"Agent", "spec.memory=object", Executed, "state by spec.object.schema, conversations about an object see the state and their own history"},
	{"Agent", "spec.object.schema", Executed, "the model changes the state with state_ops; the form is checked on every change, completeness says what is missing"},
	{"Agent", "spec.object.opener", Executed, "the first message of a conversation, rendered without a model"},
	{"Agent", "spec.object.stages", Executed, "shown to people with their artifacts"},
	{"Agent", "spec.object.transitions", Executed, ""},
	{"Agent", "spec.object.transitions.action=@publish", Executed, "the core publishes the files of params.files as a version of the agent they name, in shadow; the creator of the object or the platform confirms"},
	{"Agent", "spec.object.labels.frozen", Executed, "shown once the object left its first stage"},
	{"Agent", "spec.object.views", Executed, "read-only renderings of the object, a template over it in the snapshot"},
	{"Agent", "spec.scenarios.name", Executed, ""},
	{"Agent", "spec.scenarios.from", Unsupported, "no scenario templates"},
	{"Agent", "spec.scenarios.with", Unsupported, "no scenario templates"},
	{"Agent", "spec.fallback", Described, ""},
	{"Agent", "spec.review_every_days", Described, ""},
	{"Agent", "spec.journal.bodies", Executed, "false – steps without bodies"},
	{"Agent", "spec.outcomes", Executed, "results of runs in the journal"},
	{"Agent", "spec.object.transitions.outcome", Executed, "the result a transition sets on its run"},
	{"Agent", "spec.exceptions", Described, ""},

	{"Scenario", "metadata.name", Executed, ""},
	{"Scenario", "metadata.description", Described, ""},
	{"Scenario", "spec.triggers.type=event", Executed, "team webhook of the connection"},
	{"Scenario", "spec.triggers.type=schedule", Executed, "Moscow time"},
	{"Scenario", "spec.triggers.type=message", Executed, "channel driver, conversation per thread"},
	{"Scenario", "spec.triggers.type=call", Executed, ""},
	{"Scenario", "spec.triggers.type=input_change", Unsupported, "no launch on a change of another run's output"},
	{"Scenario", "spec.triggers.type=run", Executed, "starts when a run of the scenario named in source ends well, with its event and object"},
	{"Scenario", "spec.triggers.type=object", Executed, "a person starts it over an object, POST /v1/objects/{id}/runs"},
	{"Scenario", "spec.object.label", Executed, "the button of the scenario on the object; only with a trigger of type object"},
	{"Scenario", "spec.object.reads", Executed, "the fields the input carries; a scenario of an event or a call gets the object its key names (X-Charter-Object-Key), with {object, event} for input"},
	{"Scenario", "spec.object.writes", Executed, "the fields state_ops may change"},
	{"Scenario", "spec.object.checks", Executed, "a template over the object: what keeps the scenario from starting, 409 not_ready"},
	{"Scenario", "spec.starts", Executed, "scenarios over the object the model of a conversation starts on the word of the person, with its answer"},
	{"Scenario", "spec.triggers.source", Executed, "bound by the connection"},
	{"Scenario", "spec.triggers.filter", Described, "the source filters events"},
	{"Scenario", "spec.triggers.schedule", Executed, ""},
	{"Scenario", "spec.level", Executed, "level 1 cannot use tools"},
	{"Scenario", "spec.input_schema", Executed, "the input is checked before the model"},
	{"Scenario", "spec.model_params", Executed, "over spec.model.params of the agent, key by key"},
	{"Scenario", "spec.output_schema", Executed, "up to two corrections with the validation error"},
	{"Scenario", "spec.inputs_from", Unsupported, "no inputs from other scenarios"},
	{"Scenario", "spec.instructions", Executed, ""},
	{"Scenario", "spec.tools", Executed, ""},
	{"Scenario", "spec.gather", Executed, "the core reads one page before the model and gives it the fields named"},
	{"Scenario", "spec.gather.empty", Executed, "nothing found in every source ends the run with the result, without the model"},
	{"Scenario", "spec.autonomy", Executed, "advise never runs an action"},
	{"Scenario", "spec.changes", Executed, "the model calls them while it works, each at most max times a run; those that need a person are not offered"},
	{"Scenario", "spec.actions", Executed, "one by one in their order, each once; a failure keeps back what stands on it"},
	{"Scenario", "spec.actions.input", Executed, "null in the output leaves the step out"},
	{"Scenario", "spec.actions.confirm", Executed, "person: one question about the step and everything after it"},
	{"Scenario", "spec.actions.important", Executed, "not done, it keeps back every step after it"},
	{"Scenario", "spec.actions.after", Executed, "the steps it stands on"},
	{"Scenario", "spec.actions.render", Executed, "a template draws a field of the arguments from the result"},
	{"Scenario", "spec.actions.outcome", Executed, "the result of the run once the step is done; the last one done sets it"},
	{"Scenario", "spec.outcomes", Executed, "narrows the results of the agent; [] – none declared"},
	{"Scenario", "spec.approval.approvers", Unsupported, "anyone the channel lets press the button approves"},
	{"Scenario", "spec.approval.timeout", Executed, ""},
	{"Scenario", "spec.approval.on_timeout=cancel", Executed, ""},
	{"Scenario", "spec.approval.on_timeout=fallback", Unsupported, "a timeout always cancels"},
	{"Scenario", "spec.approval.distinct_approver", Executed, ""},
	{"Scenario", "spec.checks", Executed, "a template over the result after its schema; problems send the answer back once, like a schema"},
	{"Scenario", "spec.idempotency.key", Unenforced, "the core keys by object, scenario and input fingerprint"},
	{"Scenario", "spec.idempotency.on_repeat", Executed, ""},
	{"Scenario", "spec.artifacts", Unsupported, "actions are recorded, nothing is done on object close"},
	{"Scenario", "spec.on_failure=requester", Executed, ""},
	{"Scenario", "spec.on_failure=owner", Unsupported, "failures go to the place the run answers in"},
	{"Scenario", "spec.eval", Executed, "agentctl eval runs the cases through the core steps, without the action and the answer"},
	{"Scenario", "spec.feedback.unit=response", Executed, "people rate an agent's answer in a web conversation, on by default"},
	{"Scenario", "spec.feedback.unit=item", Unsupported, "ratings of items of an answer are not collected"},
	{"Scenario", "spec.feedback.items_path", Unsupported, "ratings of items of an answer are not collected"},
	{"Scenario", "spec.params", Executed, "JSON Schema per parameter; values go into the model context and the response template as .params"},
	{"Scenario", "spec.response", Executed, ""},

	{"Connection", "metadata.name", Executed, ""},
	{"Connection", "metadata.team", Executed, "journal"},
	{"Connection", "metadata.owner", Described, ""},
	{"Connection", "spec.agent.name", Executed, ""},
	{"Connection", "spec.agent.versions", Described, "the connection ships in the package and binds its version"},
	{"Connection", "spec.scenarios", Executed, ""},
	{"Connection", "spec.triggers", Executed, "receiver, event, schedule, input, users, channels"},
	{"Connection", "spec.channels", Executed, "reply and shadow"},
	{"Connection", "spec.params", Executed, "checked against the scenario parameter schemas"},
	{"Connection", "spec.knowledge.path", Executed, "the team's files under knowledge/ go into the model context after the agent's"},
	{"Connection", "spec.budgets", Unsupported, "no per-connection limits"},
	{"Connection", "spec.status", Executed, ""},
}

func support(kind, path string) FieldSupport {
	for _, f := range Fields {
		if f.Kind == kind && f.Path == path {
			return f
		}
	}
	panic("pkg: no support row for " + kind + " " + path)
}

// checkSupport reports fields the core does not execute: set unsupported fields are problems,
// required fields the core does not enforce are warnings.
func checkSupport(p *Package, ps, ws *Problems) {
	unsupported := func(file, kind, path string, set bool) {
		if set {
			f := support(kind, path)
			ps.add(file, "%s is not supported by this core: %s", path, f.Note)
		}
	}
	unenforced := func(file, kind, path string, set bool) {
		if set {
			f := support(kind, path)
			ws.add(file, "%s is not enforced by this core: %s", path, f.Note)
		}
	}

	a, file := p.Agent.Spec, "agent.yml"
	unsupported(file, "Agent", "spec.persona_includes", len(a.PersonaIncludes) > 0)
	unsupported(file, "Agent", "spec.budgets.max_cost_per_run", a.Budgets.MaxCostPerRun > 0)
	unenforced(file, "Agent", "spec.data_classes", len(a.DataClasses) > 0)
	unenforced(file, "Agent", "spec.budgets.timeout", a.Budgets.Timeout != "")
	unenforced(file, "Agent", "spec.budgets.max_runs_per_day", a.Budgets.MaxRunsPerDay > 0)
	unenforced(file, "Agent", "spec.budgets.concurrency", a.Budgets.Concurrency > 0)
	for _, ref := range a.Scenarios {
		unsupported(file, "Agent", "spec.scenarios.with", len(ref.With) > 0)
	}
	if st := p.Agent.Metadata.Status; st != "" && st != "active" {
		for _, name := range sortedKeys(p.Connections) {
			if p.Connections[name].Spec.Status == "active" {
				ps.add(file, "metadata.status is %s but connection %s is active: the core runs by connection status", st, name)
			}
		}
	}

	for _, name := range sortedKeys(p.Scenarios) {
		s, file := p.Scenarios[name].Spec, "scenarios/"+name+"/scenario.yml"
		for _, t := range s.Triggers {
			unsupported(file, "Scenario", "spec.triggers.type=input_change", t.Type == "input_change")
		}
		unsupported(file, "Scenario", "spec.inputs_from", len(s.InputsFrom) > 0)
		if s.Approval != nil {
			unsupported(file, "Scenario", "spec.approval.approvers", len(s.Approval.Approvers) > 0)
			unsupported(file, "Scenario", "spec.approval.on_timeout=fallback", s.Approval.OnTimeout == "fallback")
		}
		unsupported(file, "Scenario", "spec.artifacts", len(s.Artifacts) > 0)
		unsupported(file, "Scenario", "spec.on_failure=owner", s.OnFailure == "owner")
		unsupported(file, "Scenario", "spec.feedback.unit=item", s.Feedback != nil && s.Feedback.Unit == "item")
		unsupported(file, "Scenario", "spec.feedback.items_path", s.Feedback != nil && s.Feedback.ItemsPath != "")
		unenforced(file, "Scenario", "spec.idempotency.key", len(s.Idempotency.Key) > 0)
	}

	for _, name := range sortedKeys(p.Connections) {
		c, file := p.Connections[name].Spec, p.Connections[name].File
		unsupported(file, "Connection", "spec.budgets", len(c.Budgets) > 0)
	}
}

// SupportTable renders the support matrix as a Markdown table.
func SupportTable() string {
	var b strings.Builder
	b.WriteString("| Kind | Field | Support | Note |\n|---|---|---|---|\n")
	for _, f := range Fields {
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", f.Kind, f.Path, f.Support, f.Note)
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
