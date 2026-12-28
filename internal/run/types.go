// Package run drives every agent run through its ten steps.
//
// A run is a fixed state machine. Each transition is one transaction that changes
// the run state, records the step and enqueues the next job. After a restart the
// queue picks up unfinished jobs and the run continues from the step it was on.
package run

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/telemetry"
)

// State is a step of the run state machine.
type State string

const (
	Accepted   State = "accepted"   // 1. accept
	Filtering  State = "filtering"  // 2. filter duplicates, kill switch
	Preparing  State = "preparing"  // 3. assemble input
	Modeling   State = "model"      // 4. call the model
	Validating State = "validating" // 5. validate output
	Checking   State = "checking"   // 6. checks before action
	Approving  State = "approving"  // 7. wait for approval
	Executing  State = "executing"  // 8. execute action
	Responding State = "responding" // 9. respond
	Recording  State = "recording"  // 10. write run record
	Done       State = "done"
)

// Final run statuses.
const (
	StatusOK             = "ok"
	StatusInvalid        = "invalid"
	StatusFailed         = "failed"
	StatusSkipped        = "skipped"
	StatusBudgetExceeded = "budget_exceeded"
	StatusSuspended      = "suspended"
	StatusCancelled      = "cancelled"
	// StatusPartial: some of the changes of the run are made, some are not.
	StatusPartial = "partial"
)

// Envelope is the launch envelope.
type Envelope struct {
	DeliveryID string     `json:"delivery_id"`
	Trigger    Trigger    `json:"trigger"`
	Connection string     `json:"connection"`
	Object     Object     `json:"object"`
	Initiator  Initiator  `json:"initiator"`
	ReceivedAt time.Time  `json:"received_at"`
	Deadline   *time.Time `json:"deadline,omitempty"`
	// Reply is where the answer goes when the launch has a place to answer in (a thread, a chat).
	Reply *driver.Target `json:"reply,omitempty"`
	// Shadow: the connection is in shadow, the answer goes only to its shadow channel, if any.
	Shadow bool `json:"shadow,omitempty"`
	// Ungranted: the connection has no grant, so the run never speaks as an account of the agent.
	Ungranted bool `json:"ungranted,omitempty"`
	// Conversation is set for message triggers: the message and the conversation it belongs to.
	Conversation *Conversation `json:"conversation,omitempty"`
	// Talk: the conversation is a talk of a person in the UI (spec 025). Its answers and its questions stay
	// there: such a run writes to no channel, whatever the connection says. Only the core sets it.
	Talk    bool            `json:"talk,omitempty"`
	Payload json.RawMessage `json:"payload"`
	// Trace is fixed at accept time; see package telemetry.
	Trace telemetry.Trace `json:"trace"`
	// Webhook is the webhook the event came by (spec 026). Such a run is repeated by its delivery alone:
	// an object that comes back to a state it was in is a new event. Without a place to answer in it
	// writes nowhere: the answer stays in the run, people decide in the UI.
	Webhook string `json:"webhook,omitempty"`
	// KeySource is where Object.Key came from (KeyOrigin): only the core sets it, for an event of a webhook whose
	// map takes the key from the body. A run another run starts has none.
	KeySource string `json:"key_source,omitempty"`
	// StartedBy is the run whose answer started this one over their object (spec.starts): its card tells how
	// this one ended.
	StartedBy string `json:"started_by,omitempty"`
	// Prepare is the preparation of a transition the run is a step of.
	Prepare *PrepareMark `json:"prepare,omitempty"`
	// Intake is who hands the run in through the API; nil for the drivers and the core itself.
	Intake *Intake `json:"-"`
	// Denied is the refusal of an entitlement of a launch without a caller to answer (a schedule, a
	// message): the run is kept and ends suspended at the filter, so the refusal is in the journal.
	Denied *Refusal `json:"denied,omitempty"`
	// open makes the talk of the message in the transaction that takes it.
	open func(ctx context.Context, tx pgx.Tx) error
}

// Refusal is what an entitlement said no to.
type Refusal struct {
	Entitlement string `json:"entitlement"`
	Reason      string `json:"reason"`
}

type Trigger struct {
	Type   string `json:"type"` // event, schedule, message, call, input_change
	Source string `json:"source"`
	// Schedule is the cron of a schedule trigger in a package scenario; empty in an envelope.
	Schedule string `json:"schedule,omitempty"`
}

// Conversation is a message in a conversation, as a channel driver hands it to the core.
// The core does not know channels: a conversation ID is whatever the driver keeps stable,
// a Mattermost thread, a chat, a ticket.
type Conversation struct {
	ID        string `json:"id"`
	MessageID string `json:"message_id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	// Files and links the author attached (web conversations about an object): ids and addresses only.
	Files []string `json:"files,omitempty"`
	Links []string `json:"links,omitempty"`
	// Quote is an answer of the published agent the draft changes, shown with the message.
	Quote *Quote `json:"quote,omitempty"`
	// Connected are the connections the message tells of: the core wrote it, not the author (Engine.Connected).
	Connected []ConnectedItem `json:"connected,omitempty"`
}

type Object struct {
	Key string `json:"key,omitempty"`
	// ID is set when the object is a business object of the core (memory: object).
	ID string `json:"id,omitempty"`
}

type Initiator struct {
	Kind string `json:"kind"` // human, system, agent
	ID   string `json:"id,omitempty"`
	Ref  string `json:"ref,omitempty"`
	// Account is the account of a person who started the run in the UI; empty from a chat or a system
	Account string `json:"account,omitempty"`
	// Token: a token of the account started it, not the person themselves.
	Token bool `json:"token,omitempty"`
}

// Scenario is the part of a package scenario the run engine needs.
// The full v1 package format is loaded by the registry.
type Scenario struct {
	Name string `json:"name"`
	// Description is metadata.description of the scenario, for people (spec 012): the label of its node.
	Description  string          `json:"description,omitempty"`
	Level        int             `json:"level"`
	ModelClass   string          `json:"model_class"`
	ModelParams  map[string]any  `json:"model_params,omitempty"`
	Instructions string          `json:"instructions"`
	InputSchema  json.RawMessage `json:"input_schema,omitempty"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	Tools        []string        `json:"tools,omitempty"`
	// Functions are the package scripts the scenario declares in Tools (script.<name>).
	Functions []driver.ScriptFunction `json:"functions,omitempty"`
	// Gather is what the core reads before the model.
	Gather       []gather.Source `json:"gather,omitempty"`
	MaxSteps     int             `json:"max_steps,omitempty"`
	MaxToolCalls int             `json:"max_tool_calls,omitempty"`
	// MaxTokens is how many tokens a run may take; a version stored before the field has it in its package (load).
	MaxTokens int    `json:"max_tokens,omitempty"`
	Autonomy  string `json:"autonomy"` // advise, act
	Action    string `json:"action,omitempty"`
	// Actions are the changes of a run in their order; Changes reads them, also of a version stored before there
	// was a list. The single fields beside it are written for a core of an earlier release (SetActions).
	Actions []ActionStep `json:"actions,omitempty"`
	// Loop is what the model may change itself while it works; its functions are among Tools too.
	Loop []LoopChange `json:"loop,omitempty"`
	// Question is how the question about the changes is asked; nil – by the defaults of the core.
	Question *Approval `json:"question,omitempty"`
	// ActionInput is the output field with the action arguments; empty means the whole output.
	ActionInput string    `json:"action_input,omitempty"`
	Approval    *Approval `json:"approval,omitempty"`
	Idempotency string    `json:"idempotency,omitempty"` // update, skip
	// Template renders the answer for people (Go text/template, see package render).
	Template string `json:"template,omitempty"`
	// Checks check the result after its schema: a template whose lines are problems.
	Checks *Checks `json:"checks,omitempty"`
	// ActionRender are fields of the action arguments a template draws from the result, by field.
	ActionRender map[string]string `json:"action_render,omitempty"`
	// Triggers are the logical launch sources of the scenario; a connection binds them to real events.
	Triggers []Trigger `json:"triggers,omitempty"`
	// Memory is the agent's memory kind: none, thread (conversation history goes into the input), object.
	Memory string `json:"memory,omitempty"`
	// Params are the parameter defaults; a run sees them merged with its connection's values.
	Params map[string]any `json:"params,omitempty"`
	// Knowledge are the agent's knowledge files; a run adds its connection's files.
	Knowledge []Doc `json:"knowledge,omitempty"`
	// Transition is set on the scenario the compiler makes of a transition of the object: its run has
	// no model step, the action's parameters come from a template over the object.
	Transition *Transition `json:"transition,omitempty"`
	// Object is set on a scenario that works on an object: one a person starts over it (trigger type
	// object, ObjectAction) or one of an event or a call whose object key names it (spec 017).
	Object *ScenarioObject `json:"object,omitempty"`
	// Starts are the scenarios over the object a conversation of this one may start (spec.starts).
	Starts []Start `json:"starts,omitempty"`
	// NoJournalBodies keeps the steps of its runs without bodies (spec.journal.bodies: false of the
	// agent). Inverted so that versions stored before the field keep their bodies.
	NoJournalBodies bool `json:"no_journal_bodies,omitempty"`
	// Outcomes are the results a run of the scenario may come to, as the package declares them; none –
	// results are not declared. ActionOutcome is the result a successful action sets.
	Outcomes      []Outcome `json:"outcomes,omitempty"`
	ActionOutcome string    `json:"action_outcome,omitempty"`
}

// LoopChange is a function the model may change a system by while it works, at most Max times a run.
type LoopChange struct {
	Function string `json:"function"`
	Max      int    `json:"max"`
}

// Checks are the checks of the result of a scenario: a template in the dialect of the answer whose
// every non-empty line is a problem ("warning: " – a warning), and what the journal counts at each check.
type Checks struct {
	Template   string `json:"template"`
	CountItems string `json:"count_items,omitempty"`
	CountBy    string `json:"count_by,omitempty"`
}

// Outcome is a result a run may come to: its id, its words for people and whether it is good.
type Outcome struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Polarity string `json:"polarity"` // positive, negative, neutral
}

// Reading are the functions the scenario reads by, the tools of the model and what the core gathers: whatever asks about
// rights asks about both.
func (s Scenario) Reading() []string {
	out := slices.Clone(s.Tools)
	for _, g := range s.Gather {
		if !slices.Contains(out, g.Function) {
			out = append(out, g.Function)
		}
	}
	return out
}

// ObjectAction says whether people start the scenario over an object: an action of the object in the
// UI. A scenario of an event with spec.object works on the object its key names and is no action.
func (s Scenario) ObjectAction() bool {
	return s.Object != nil && slices.ContainsFunc(s.Triggers, func(t Trigger) bool { return t.Type == TriggerObject })
}

// outcome finds a declared result by id.
func (s Scenario) outcome(id string) (Outcome, bool) {
	for _, o := range s.Outcomes {
		if o.ID == id {
			return o, true
		}
	}
	return Outcome{}, false
}

// ScenarioObject: what a scenario started over an object sees and may change. Reads are the fields
// its input carries, all when empty; Writes the fields its state_ops may change, none when empty.
type ScenarioObject struct {
	Label  string   `json:"label"`
	Reads  []string `json:"reads,omitempty"`
	Writes []string `json:"writes,omitempty"`
}

// TriggerRun is the trigger of a scenario that starts when a run of another scenario of the agent ends
// well; its source is that scenario.
const TriggerRun = "run"

// TriggerObject is the trigger of a run a person starts over an object; its source is the scenario.
const TriggerObject = "object"

// ActionPublish is the built-in action of a transition that publishes a package made of the object's
// files in this installation.
const ActionPublish = "@publish"

// TransitionPrefix names the scenarios of transitions: "@transition/<to>". A package scenario
// cannot start with "@".
const TransitionPrefix = "@transition/"

// Transition is a move of an object from one stage to the next on a person's command.
type Transition struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Requires string `json:"requires,omitempty"` // complete
	// Params is the template of the action's JSON parameters (see object.Params).
	Params string `json:"params"`
	// ResultArtifacts is the path in the tool's answer to the array of artifacts it made: ".artifacts".
	ResultArtifacts string `json:"result_artifacts,omitempty"`
	// Outcome is the result the transition sets on its run once it is done; empty – none.
	Outcome string `json:"outcome,omitempty"`
}

// Doc is a knowledge file that goes into the model context.
type Doc struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Approval configures step 7.
type Approval struct {
	Timeout   Duration `json:"timeout"`
	OnTimeout string   `json:"on_timeout"` // cancel, fallback
	// DistinctApprover requires the approver to differ from the initiator.
	DistinctApprover bool `json:"distinct_approver,omitempty"`
	// Approvers are the roles on the object that may answer a person's wait; empty means owner.
	Approvers []string `json:"approvers,omitempty"`
}

// Package is the stored agent package as the engine reads it.
type Package struct {
	Scenarios map[string]Scenario `json:"scenarios"`
	// Skills are the skills of the version, for people reading its runs; their text is in the
	// instructions of the scenarios.
	Skills []SkillInfo `json:"skills,omitempty"`
	// Systems are what the package describes itself.
	Systems integration.OwnSystems `json:"systems,omitempty"`
	// Object is the business object of an agent with memory: object.
	Object *ObjectSpec `json:"object,omitempty"`
	// Connections are the teams that use the agent. A package without connections is from before
	// connections were stored: launches name any connection and nothing is scheduled.
	Connections map[string]Connection `json:"connections,omitempty"`
	// Agent is the card as written; the engine reads its identities.
	Agent struct {
		Spec struct {
			Identities []Identity `json:"identities,omitempty"`
		} `json:"spec"`
	} `json:"agent"`
}

// SkillInfo says which skill a version carries: a folder of the package (Source empty, Version the
// version of the package) or a folder of a skill source at a tag.
type SkillInfo struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Digest  string `json:"digest"`
	// OwnerVersion is metadata.version of the skill's SKILL.md, when it gives one.
	OwnerVersion string          `json:"owner_version,omitempty"`
	Files        []SkillFileInfo `json:"files"`
}

// SkillFileInfo is a file of a skill the model gets.
type SkillFileInfo struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

// Identity is an account of the agent in a system.
type Identity struct {
	System  string `json:"system"`
	Account string `json:"account"`
}

// Connection is a team's use of the agent as the engine applies it.
type Connection struct {
	Name      string   `json:"name"`
	Team      string   `json:"team"`
	Owner     string   `json:"owner"`
	Scenarios []string `json:"scenarios"`
	// Status: shadow (answers go to the shadow channel only), active, paused (no launches).
	Status string `json:"status"`
	// Triggers bind logical sources of the scenarios to this team's events. A source the connection
	// does not list does not launch the agent for this team.
	Triggers map[string]ConnectionTrigger `json:"triggers,omitempty"`
	// Channels name where the agent writes: "reply" when the launch has no place to answer in,
	// "shadow" while the connection is in shadow. Values are channel IDs of the channel driver.
	Channels map[string]string `json:"channels,omitempty"`
	Params   map[string]any    `json:"params,omitempty"`
	// Knowledge are the team's knowledge files for this connection.
	Knowledge []Doc `json:"knowledge,omitempty"`
	// ScenarioParams are the parameters each enabled scenario runs with for this team:
	// the scenario defaults with the connection's values over them.
	ScenarioParams map[string]map[string]any `json:"scenario_params,omitempty"`
}

// ConnectionTrigger is the team side of a logical source.
type ConnectionTrigger struct {
	// Receiver is the webhook format of an event source: raw (default) or a format driver of the installation.
	// For a message source, ReceiverWeb means the core's own API receives the messages (conversations
	// about objects); empty means the channel drivers of the agent identities.
	Receiver string `json:"receiver,omitempty"`
	// Schedule overrides the cron of a schedule source.
	Schedule string `json:"schedule,omitempty"`
	// Event maps the body a system sends to a webhook of an event source to the input; nil – the body is
	// the input.
	Event *eventmap.Spec `json:"event,omitempty"`
	// Input is the run input of a schedule source.
	Input json.RawMessage `json:"input,omitempty"`
	// Users may talk to the agent through a message source; with Groups empty too, anyone the channel lets in.
	Users []string `json:"users,omitempty"`
	// Groups are OIDC groups of people who may talk through a message source with receiver web
	// (people of the UI); a person passes if named in Users or a member of one of Groups.
	Groups []string `json:"groups,omitempty"`
	// Channels limit a message source to places of the channel driver (channel IDs); empty means everywhere.
	Channels []string `json:"channels,omitempty"`
}

// ReceiverWeb is the receiver of a message source served by the core API, not by a channel driver.
const ReceiverWeb = "web"

// ObjectSpec is the business object of an agent: the schema of its state, the opener template of a
// conversation and the stages people see.
type ObjectSpec struct {
	// Schema is the JSON Schema of the state, kept as text: the stored package is jsonb, which
	// reorders keys, and the order of the fields is the order people see them in.
	Schema string  `json:"schema"`
	Opener string  `json:"opener,omitempty"`
	Stages []Stage `json:"stages,omitempty"`
	// Transitions people may start, for the UI; their runs follow the scenarios TransitionPrefix+To.
	Transitions []TransitionView `json:"transitions,omitempty"`
	Labels      ObjectLabels     `json:"labels,omitempty"`
	Views       []ViewSpec       `json:"views,omitempty"`
	// Actions are the scenarios people may start over the object, in the order of the package.
	Actions []ObjectAction `json:"actions,omitempty"`
}

// ObjectAction is a scenario people may start over the object, with its button.
type ObjectAction struct {
	Scenario string   `json:"scenario"`
	Label    string   `json:"label"`
	Reads    []string `json:"reads,omitempty"`
	Writes   []string `json:"writes,omitempty"`
	// Checks is the template of what keeps the scenario from starting; the snapshot does not show it.
	Checks string `json:"checks,omitempty"`
}

// ObjectLabels are the words a window uses for the object; empty ones fall back to its own.
type ObjectLabels struct {
	// Frozen says what happened to the state once the object left its first stage and it stopped changing.
	Frozen string `json:"frozen,omitempty"`
}

// ViewSpec is a read-only rendering of the object: a template over it.
type ViewSpec struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Template string `json:"template"`
}

// TransitionView is a transition as people see it.
type TransitionView struct {
	From      string   `json:"from"`
	To        string   `json:"to"`
	On        string   `json:"on,omitempty"`
	Requires  string   `json:"requires,omitempty"`
	Approvers []string `json:"approvers"`
	Action    string   `json:"action"`
	Label     string   `json:"label,omitempty"`
	Hint      string   `json:"hint,omitempty"`
	// Checks is the template of what keeps the transition from starting; the snapshot does not show it.
	Checks string `json:"checks,omitempty"`
	// Params is the template of the action's parameters; a built-in action checks them at the command.
	// The snapshot does not show it.
	Params string `json:"params,omitempty"`
	// Problems are what keeps it from starting now, in the snapshot.
	Problems []string `json:"problems,omitempty"`
	// Prepare is what the package runs before the transition, on one command.
	Prepare *PrepareSpec `json:"prepare,omitempty"`
	// Notes are what could be better and holds nothing, in the snapshot.
	Notes []string `json:"notes,omitempty"`
	// Arguments are those of the problems that say a step gives a function other arguments than it takes: the core found
	// them once the system was connected, and a preparation mends them.
	Arguments []string `json:"arguments,omitempty"`
	// Midway are the changes the agent would make while it works and may not yet, of a transition that publishes.
	Midway []DraftMidway `json:"midway,omitempty"`
	// Questions are what only a person can answer before the preparation goes on, in the snapshot.
	Questions []Question `json:"questions,omitempty"`
}

// Stage is a stage of an object and the artifacts it produces.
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

// Connection statuses.
const (
	ConnShadow = "shadow"
	ConnActive = "active"
	ConnPaused = "paused"
)

// enables reports whether the connection runs the scenario.
func (c Connection) enables(scenario string) bool {
	for _, s := range c.Scenarios {
		if s == scenario {
			return true
		}
	}
	return false
}

// Duration is a time.Duration encoded as a Go duration string ("1h30m").
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Who sees an agent in the chat of the UI besides its owner and the administrators (agents.visible_to).
const (
	SeenByOwner        = "owner"
	SeenByOrg          = "org"
	SeenByInstallation = "installation"
)

// webAllows says whether a person of the UI may talk through a web source. The owner of the agent and the
// administrators (owns) may always; others when the agent is open (seenBy), and of them only the users and the groups
// the source names, if it names any. Whether the agent is of their organization the caller asks.
func (ct ConnectionTrigger) webAllows(seenBy, author string, groups []string, owns bool) bool {
	return owns || (seenBy == SeenByOrg || seenBy == SeenByInstallation) && ct.allows(author, groups)
}

// allows says whether an author may talk through a message source of a channel: anyone when the source names no
// users and no groups, else a named user or a member of a named group. For the UI it is webAllows.
func (ct ConnectionTrigger) allows(author string, groups []string) bool {
	if len(ct.Users) == 0 && len(ct.Groups) == 0 {
		return true
	}
	if slices.Contains(ct.Users, author) {
		return true
	}
	for _, g := range groups {
		if slices.Contains(ct.Groups, g) {
			return true
		}
	}
	return false
}
