// Package pkg loads and validates agent packages in the Charter v1 format.
//
// A package is a directory:
//
//	agent.yml                       agent card (kind: Agent)
//	persona.md                      role
//	scenarios/<name>/scenario.yml   scenario (kind: Scenario)
//	scenarios/<name>/instructions.md
//	scenarios/<name>/input.schema.json
//	scenarios/<name>/output.schema.json
//	scenarios/<name>/eval/cases/*.yml
//	knowledge/*                     knowledge files named in agent.yml and connections
//	connections/<team>.yml          team connections (kind: Connection)
//	brief.md                        the request in plain words; not part of a version (see Brief)
package pkg

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
)

// APIVersion is the package format version this code reads.
const APIVersion = "charter.dev/v1"

// Package is a loaded and validated agent package.
type Package struct {
	Agent       Agent
	Persona     string
	Scenarios   map[string]*Scenario
	Connections map[string]*Connection
	// IntegrationFiles are the files of the integrations that lie in their own folders, by name.
	IntegrationFiles map[string]string
	// Systems are the systems the package describes itself (systems/<name>.yml): the core sends their requests.
	Systems integration.OwnSystems
	// Warnings are required fields this core does not enforce; they do not stop the package.
	Warnings Problems
	// Knowledge are the knowledge files of the package (knowledge/...) by path.
	Knowledge map[string]string
	// SkillFiles are the skills of the agent with the files the model gets, in the order of spec.skills.
	SkillFiles []SkillFiles
	// SkillRefs are the skills of skill sources: fetched when the package is published (AddSkills).
	SkillRefs []SkillRef
	// ObjectSchema and ObjectOpener are the files spec.object names, read.
	ObjectSchema json.RawMessage
	ObjectOpener string
	// TransitionParams are the parameter templates of spec.object.transitions, read, by target stage.
	TransitionParams map[string]string
	// ViewTemplates are the templates of spec.object.views, read, by view id.
	ViewTemplates map[string]string
	// TransitionChecks are the checks templates of spec.object.transitions, read, by target stage.
	TransitionChecks map[string]string
	// TransitionNotes are the notes templates of their preparations, read, by target stage.
	TransitionNotes map[string]string
	// TransitionQuestions are the questions templates of their preparations, read, by target stage.
	TransitionQuestions map[string]string
	// scriptFiles are the folders of the scripts of spec.functions, by function.
	scriptFiles map[string][]driver.ScriptFile
}

type Metadata struct {
	Name    string `json:"name"`
	Team    string `json:"team,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Version string `json:"version,omitempty"`
	Status  string `json:"status,omitempty"`
	// Description says in a line what the agent or the scenario does; people read it in the section Agents.
	Description string `json:"description,omitempty"`
}

type Agent struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Metadata   Metadata  `json:"metadata"`
	Spec       AgentSpec `json:"spec"`
}

type AgentSpec struct {
	Description     string         `json:"description"`
	Goals           []string       `json:"goals,omitempty"`
	Duties          []string       `json:"duties"`
	NotDuties       []string       `json:"not_duties"`
	Persona         string         `json:"persona"`
	PersonaIncludes []string       `json:"persona_includes,omitempty"`
	Model           Model          `json:"model"`
	DataClasses     []string       `json:"data_classes"`
	Identities      []Identity     `json:"identities,omitempty"`
	Tools           []Tool         `json:"tools,omitempty"`
	Skills          []Skill        `json:"skills,omitempty"`
	Functions       []Function     `json:"functions,omitempty"`
	Integrations    []Integration  `json:"integrations,omitempty"`
	Knowledge       []Knowledge    `json:"knowledge,omitempty"`
	Budgets         Budgets        `json:"budgets"`
	Memory          string         `json:"memory"`
	Object          *ObjectSpec    `json:"object,omitempty"`
	Scenarios       []ScenarioRef  `json:"scenarios"`
	Fallback        string         `json:"fallback"`
	ReviewEveryDays int            `json:"review_every_days"`
	Exceptions      []Exception    `json:"exceptions,omitempty"`
	Journal         *AgentJournal  `json:"journal,omitempty"`
	Outcomes        []Outcome      `json:"outcomes,omitempty"`
	Extra           map[string]any `json:"-"`
}

// Outcome is a result a run of the agent may come to (spec.outcomes): the core knows its polarity,
// the words are the package's.
type Outcome struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Polarity string `json:"polarity"`
}

// AgentJournal is how the journal keeps the runs of the agent. Bodies false keeps the steps without
// their bodies (what the model got and answered, tool inputs and outputs); unset means true.
type AgentJournal struct {
	Bodies *bool `json:"bodies,omitempty"`
}

// NoBodies says the journal keeps no bodies of the agent's steps.
func (s AgentSpec) NoBodies() bool {
	return s.Journal != nil && s.Journal.Bodies != nil && !*s.Journal.Bodies
}

// ObjectSpec describes the business object of an agent with memory: object: the schema of its
// state, the first message of a conversation about it and the stages people see.
type ObjectSpec struct {
	Schema      string       `json:"schema"`
	Opener      string       `json:"opener,omitempty"`
	Stages      []Stage      `json:"stages,omitempty"`
	Transitions []Transition `json:"transitions,omitempty"`
	// Labels are the words a window uses for the object, so the core and its UI carry none of one agent.
	Labels run.ObjectLabels `json:"labels,omitempty"`
	// Views are read-only renderings of the object a window shows next to it.
	Views []View `json:"views,omitempty"`
}

// ScenarioObject: a scenario a person starts over an object, a review say. Label is its button; Reads
// are the fields its input carries (all when empty), Writes the fields its state_ops may change (none
// when empty).
type ScenarioObject struct {
	Label  string   `json:"label"`
	Reads  []string `json:"reads,omitempty"`
	Writes []string `json:"writes,omitempty"`
	// Checks is the path of a template over the object that writes what keeps the scenario from starting.
	Checks string `json:"checks,omitempty"`
}

// Prepare is the preparation of a transition: Steps run in order, Repair is the one of them that runs once
// more when the checks still hold the transition, Notes the path of a template of what could be better.
type Prepare struct {
	Label  string            `json:"label"`
	Steps  []run.PrepareStep `json:"steps"`
	Repair string            `json:"repair,omitempty"`
	Notes  string            `json:"notes,omitempty"`
	// Questions is the path of a template that writes, as JSON, what only a person can answer before it goes on.
	Questions string `json:"questions,omitempty"`
}

// View is a read-only rendering of the object: a template over it, drawn as preformatted text. A line
// ending in " #@<field>" leads to that field; the marker is not shown.
type View struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Template string `json:"template"`
}

// Transition moves the object from one stage to the next on a person's command: the action's
// parameters come from a template over the object, people in approvers confirm them, the action runs
// once, its artifacts and the new stage are written with its result.
type Transition struct {
	From string `json:"from"`
	To   string `json:"to"`
	// On: message – a message of a person at stage From makes the move, before the agent reads it; only
	// for a transition without an action.
	On string `json:"on,omitempty"`
	// Requires: complete – the state is complete by its schema.
	Requires  string   `json:"requires,omitempty"`
	Approvers []string `json:"approvers,omitempty"`
	Timeout   string   `json:"timeout,omitempty"`
	// Action is the tool function, "ref.function" from spec.tools.
	Action string `json:"action"`
	// Params is the template file of the action's JSON parameters.
	Params string `json:"params"`
	// ResultArtifacts is the path in the tool's answer to the array of artifacts it made.
	ResultArtifacts string `json:"result_artifacts,omitempty"`
	// Label is the button that starts the transition, Hint what happens once it is confirmed.
	Label string `json:"label,omitempty"`
	Hint  string `json:"hint,omitempty"`
	// Checks is a template over the object that writes what keeps the transition from starting, one
	// line each; nothing written – it may start.
	Checks string `json:"checks,omitempty"`
	// Prepare is what the core runs before the transition, on one command: the scenarios over the object that
	// lead to it, one after another.
	Prepare *Prepare `json:"prepare,omitempty"`
	// Outcome is the result of the agent the transition sets on its run.
	Outcome string `json:"outcome,omitempty"`
}

// Stage is a stage of the object and the artifacts it produces.
type Stage struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Artifacts []ArtifactSlot `json:"artifacts,omitempty"`
}

// ArtifactSlot is an artifact a stage produces.
type ArtifactSlot struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type Model struct {
	Class  string         `json:"class"`
	Params map[string]any `json:"params,omitempty"`
}

type Identity struct {
	System  string `json:"system"`
	Account string `json:"account"`
}

type Tool struct {
	Ref       string   `json:"ref"`
	Functions []string `json:"functions,omitempty"`
}

// Skill is a skill of the agent: a folder of the package, or of a skill source at a tag.
type Skill struct {
	Name    string   `json:"name,omitempty"`
	Path    string   `json:"path"`
	Source  string   `json:"source,omitempty"`
	Version string   `json:"version,omitempty"`
	Files   []string `json:"files,omitempty"`
}

type Knowledge struct {
	Path string `json:"path"`
	// Builtin names a document the core writes when the model step starts: catalog.
	Builtin string `json:"builtin,omitempty"`
}

type Budgets struct {
	Timeout         string  `json:"timeout"`
	MaxSteps        int     `json:"max_steps"`
	MaxToolCalls    int     `json:"max_tool_calls,omitempty"`
	MaxTokensPerRun int     `json:"max_tokens_per_run"`
	MaxCostPerRun   float64 `json:"max_cost_per_run,omitempty"`
	MaxRunsPerDay   int     `json:"max_runs_per_day"`
	Concurrency     int     `json:"concurrency"`
}

type ScenarioRef struct {
	Name string         `json:"name"`
	From string         `json:"from,omitempty"`
	With map[string]any `json:"with,omitempty"`
}

type Exception struct {
	Requirement string `json:"requirement"`
	Reason      string `json:"reason"`
	Until       string `json:"until"`
	Owner       string `json:"owner"`
}

type Scenario struct {
	APIVersion string       `json:"apiVersion"`
	Kind       string       `json:"kind"`
	Metadata   Metadata     `json:"metadata"`
	Spec       ScenarioSpec `json:"spec"`

	// Resolved file contents.
	Instructions string          `json:"-"`
	InputSchema  json.RawMessage `json:"-"`
	OutputSchema json.RawMessage `json:"-"`
	Template     string          `json:"-"`
	// ChecksText is the text of the spec.checks template.
	ChecksText string `json:"-"`
	// ObjectChecks is the text of the spec.object.checks template.
	ObjectChecks string `json:"-"`
	EvalCases    int    `json:"-"`
	Cases        []Case `json:"-"`
}

type ScenarioSpec struct {
	Triggers     []Trigger   `json:"triggers"`
	Level        int         `json:"level"`
	InputSchema  string      `json:"input_schema"`
	OutputSchema string      `json:"output_schema"`
	InputsFrom   []InputFrom `json:"inputs_from,omitempty"`
	Instructions string      `json:"instructions"`
	// ModelParams go over the parameters of the agent's model, key by key: scenarios of one agent may
	// need different reasoning.
	ModelParams map[string]any `json:"model_params,omitempty"`
	Tools       []string       `json:"tools,omitempty"`
	// Gather is what the core reads before the model.
	Gather   []gather.Source `json:"gather,omitempty"`
	Autonomy string          `json:"autonomy"`
	// Actions are the changes of a run in their order.
	Actions []Action `json:"actions,omitempty"`
	// Changes are what the model may change itself while it works.
	Changes []Change `json:"changes,omitempty"`
	// Approval is how the question about the steps that wait for a person is asked.
	Approval *Approval `json:"approval,omitempty"`
	// Object sets what a scenario started over an object (trigger type object) sees and may change.
	Object *ScenarioObject `json:"object,omitempty"`
	// Starts are the scenarios over the object a conversation of this one may start when the person asks.
	Starts      []string    `json:"starts,omitempty"`
	Checks      *Checks     `json:"checks,omitempty"`
	Idempotency Idempotency `json:"idempotency"`
	Artifacts   []Artifact  `json:"artifacts,omitempty"`
	OnFailure   string      `json:"on_failure"`
	Eval        string      `json:"eval"`
	Feedback    *Feedback   `json:"feedback,omitempty"`
	// Params are the scenario parameters: name -> JSON Schema with an optional default.
	// A parameter without a default must be set by every connection that enables the scenario.
	Params   map[string]json.RawMessage `json:"params,omitempty"`
	Response *Response                  `json:"response,omitempty"`
	// Outcomes narrow the results of the agent for the scenario: nil – all of them, empty – none
	// declared.
	Outcomes *[]string `json:"outcomes,omitempty"`
}

// Change is a function the model may change a system by while it works, at most Max times a run.
type Change struct {
	Function string `json:"function"`
	Max      int    `json:"max"`
}

// Action is one change of the list of a scenario.
type Action struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Function string `json:"function"`
	// Input names the output field with the arguments; null in the output leaves the step out. Empty, for a single
	// step, means the whole output is the arguments.
	Input string `json:"input,omitempty"`
	// Confirm is none or person.
	Confirm   string `json:"confirm"`
	Important bool   `json:"important,omitempty"`
	// After are the steps before it without which it makes no sense.
	After []string `json:"after,omitempty"`
	// From are arguments taken from the answers of steps before it: argument to "step.field".
	From map[string]string `json:"from,omitempty"`
	// Render are fields of the arguments a template draws from the result.
	Render []ActionRender `json:"render,omitempty"`
	// Outcome is the result of the run once the step is done.
	Outcome string `json:"outcome,omitempty"`

	texts map[string]string // the templates of Render, by field
	reads []string          // the values of steps before it the templates take, "step.field"
}

// Checks are the checks of the result: a template, and what the journal counts at each check.
type Checks struct {
	Template string      `json:"template"`
	Count    *CheckCount `json:"count,omitempty"`
}

// CheckCount counts the items of a top-level array of the output by the value of one of their fields.
type CheckCount struct {
	Items string `json:"items"`
	By    string `json:"by"`
}

// ActionRender draws one field of the action arguments with a template over the result.
type ActionRender struct {
	Field    string `json:"field"`
	Template string `json:"template"`
}

// Response says how the answer is shown to people.
type Response struct {
	Template string `json:"template"`
}

type Trigger struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Filter   string `json:"filter,omitempty"`
	Schedule string `json:"schedule,omitempty"`
}

type InputFrom struct {
	Agent    string `json:"agent"`
	Scenario string `json:"scenario"`
	Field    string `json:"field"`
}

type Approval struct {
	Approvers        []string `json:"approvers,omitempty"`
	Timeout          string   `json:"timeout,omitempty"`
	OnTimeout        string   `json:"on_timeout,omitempty"`
	DistinctApprover bool     `json:"distinct_approver,omitempty"`
}

type Idempotency struct {
	Key      []string `json:"key"`
	OnRepeat string   `json:"on_repeat"`
}

type Artifact struct {
	System  string `json:"system"`
	OnClose string `json:"on_close"`
}

type Feedback struct {
	Unit      string `json:"unit"`
	ItemsPath string `json:"items_path,omitempty"`
}

type Connection struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   Metadata       `json:"metadata"`
	Spec       ConnectionSpec `json:"spec"`

	File string `json:"-"` // path in the package
}

type ConnectionSpec struct {
	Agent     ConnectionAgent              `json:"agent"`
	Scenarios []string                     `json:"scenarios"`
	Triggers  map[string]ConnectionTrigger `json:"triggers,omitempty"`
	Channels  map[string]string            `json:"channels,omitempty"`
	Params    map[string]any               `json:"params,omitempty"`
	Knowledge []Knowledge                  `json:"knowledge,omitempty"`
	Budgets   map[string]any               `json:"budgets,omitempty"`
	Status    string                       `json:"status"`
}

// ConnectionTrigger binds a logical source of the scenarios to this team's events.
// Keys the core does not know stay for drivers that read the package.
type ConnectionTrigger struct {
	// Receiver is the webhook format of an event source: raw (default) or a format driver of the installation.
	Receiver string `json:"receiver,omitempty"`
	// Schedule overrides the cron of a schedule source.
	Schedule string `json:"schedule,omitempty"`
	// Event maps the body a system sends to a webhook of an event source to the input; nil – the body is
	// the input.
	Event *eventmap.Spec `json:"event,omitempty"`
	// Input is the run input of a schedule source.
	Input map[string]any `json:"input,omitempty"`
	// Users may talk to the agent through a message source; with Groups empty too, anyone the channel lets in.
	Users []string `json:"users,omitempty"`
	// Groups are OIDC groups of people who may talk through a message source with receiver web
	// (people of the UI); a person passes if named in Users or a member of one of Groups.
	Groups []string `json:"groups,omitempty"`
	// Channels limit a message source to places of the channel driver (channel IDs); empty means everywhere.
	Channels []string `json:"channels,omitempty"`
}

type ConnectionAgent struct {
	Name     string `json:"name"`
	Versions string `json:"versions"`
}

// Problem is one validation finding, tied to a file of the package.
type Problem struct {
	File string `json:"file"`
	Msg  string `json:"message"`
}

func (p Problem) String() string { return p.File + ": " + p.Msg }

// Problems is a list of findings; a package with problems is not applied.
type Problems []Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

func (ps *Problems) add(file, format string, args ...any) {
	*ps = append(*ps, Problem{File: file, Msg: fmt.Sprintf(format, args...)})
}
