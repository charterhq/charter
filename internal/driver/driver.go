// Package driver defines the interfaces through which the core uses external tools.
//
// Interfaces speak the language of the Charter contract, not of any tool:
// a driver translates them for Kestra, Bifrost, Mattermost and so on.
// The core never names a tool: packages name logical systems (chat, tracker), the installation
// maps them to drivers, and tool formats (webhooks, button callbacks) stay inside drivers.
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"strings"
	"time"
)

// StepRequest is one model step of a run.
type StepRequest struct {
	RunID      string
	Agent      string
	Scenario   string
	ModelClass string
	// Params are the agent's model parameters from the package (temperature, reasoning, output limit).
	Params       map[string]any
	Instructions string
	Input        json.RawMessage
	OutputSchema json.RawMessage
	// Now is when the run came, in the time zone of the installation: a model has no clock of its own. Zero says nothing.
	Now time.Time
	// Tools the step may call, as "ref.function" from the package; empty for a single model call. The
	// driver calls them only through ToolPort; the names stay for the trace and the journal.
	Tools        []string
	MaxSteps     int
	MaxToolCalls int
	// ToolCallsSpent are the tool calls earlier attempts of the run made: MaxToolCalls is a budget of the
	// run, an attempt after a failed validation or an error gets only what is left of it.
	ToolCallsSpent int
	// ModelCallsSpent are the model calls earlier attempts of the run made: MaxSteps is a budget of the
	// run too. An attempt with nothing left still makes one call without tools, to answer.
	ModelCallsSpent int
	// TokensMax is how many tokens the run may take in all, of input and output, 0 – as many as it takes. TokensSpent
	// are those of its earlier attempts. Before each call the driver sees whether what is left holds the call and the
	// answer after it: with no room for another reading the model answers now, with no room to answer it is ErrBudget.
	TokensMax, TokensSpent int
	// Feedback carries validation errors of the previous attempt, empty on the first one.
	Feedback []string
	// Rejected is the answer of the previous attempt the feedback is about, as the model gave it.
	Rejected json.RawMessage
	// Sources are what the model read in earlier attempts of the run, as it got it: a new attempt
	// knows it without calling again.
	Sources []Source
	// Traceparent links calls made by the driver to the run trace (W3C header value).
	Traceparent string
	// Attachments are files people attached to the conversation that the model should see, in the
	// order they were sent. They stay out of Input, which is kept and journaled.
	Attachments []Attachment `json:"-"`
	// Extra are tools of ToolPort the core gives on its own, to read what people have already given. They are offered for
	// ExtraSteps more calls of the model than MaxSteps, when nothing else is any more, and do not count against MaxToolCalls:
	// a large file neither takes a tool of the package from the model nor lets it use one longer.
	Extra      []string
	ExtraSteps int
	// ToolPort is the tools port with the scope the engine bound; nil means the step has no tools.
	ToolPort ScopedTools `json:"-"`
	// AlreadyDone are calls with side effects done (or failed) in earlier attempts and entries of this
	// stage: the model must not repeat a done one.
	AlreadyDone []DoneCall `json:"-"`
	// Progress, when set, hears what the step does while it runs: tool calls and their results,
	// reasoning the model shares. It is called from the step's goroutine and must not block for long.
	Progress func(StepEvent) `json:"-"`
}

// StepEvent is one thing a step did, for people watching the run. The same ID marks a tool call and
// its result.
type StepEvent struct {
	Kind StepEventKind
	ID   string
	// Tool is the package name "ref.function" of a called tool.
	Tool   string
	Input  json.RawMessage
	Output json.RawMessage
	Error  string
	// Cause is the error itself on a failed model-call-ended, for the numbers of the core.
	Cause error `json:"-"`
	// Text is the reasoning the model shared.
	Text string
	// At is when it happened by the clock of the driver; zero lets the core stamp it.
	At time.Time
	// Call is set on model-call-started and model-call-ended.
	Call *ModelCall
}

// ModelCall is one call of the model within a step.
type ModelCall struct {
	// Usage is what this call alone consumed, on model-call-ended: tokens, cost (CostUnknown without
	// a price), model, provider and finish reason.
	Usage Usage
	// Messages are what this call added to the conversation, on model-call-started: the input (with
	// its files) and the feedback on the first call, the tool results on the next ones. Instructions
	// are not among them: the core keeps those itself.
	Messages []CallMessage
	// Response is what the model answered, on model-call-ended; nil when the call failed.
	Response *CallMessage
}

// CallMessage is one message of a model call in a neutral form, not the format of a gateway.
type CallMessage struct {
	// Role is user, assistant or tool.
	Role string `json:"role"`
	// Source says where the message comes from: input (the run input), feedback (validation errors
	// of the previous attempt), tool (a tool result) or model (the model's answer).
	Source     string     `json:"source"`
	Text       string     `json:"text,omitempty"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []CallTool `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Files      []CallFile `json:"files,omitempty"`
}

// Source is the answer of a function the model read in an earlier attempt of the run.
type Source struct {
	Tool string
	Args json.RawMessage
	Text string
	// Cut: the model got the answer cut.
	Cut bool
	// Bare: Text is the answer without what the model read in it; only another call gives that back.
	Bare bool
}

// Sources of a CallMessage.
const (
	SourceInput    = "input"
	SourceFeedback = "feedback"
	SourceTool     = "tool"
	SourceModel    = "model"
	SourceCore     = "core" // words of the core in the middle of the talk: that no tools are left
)

// CallTool is a tool call the model asked for; Tool is the package name "ref.function".
type CallTool struct {
	ID    string          `json:"id"`
	Tool  string          `json:"tool"`
	Input json.RawMessage `json:"input,omitempty"`
}

// CallFile names a file the call carried, without its bytes.
type CallFile struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
}

type StepEventKind string

const (
	ToolCalled    StepEventKind = "tool-called"
	ToolAnswered  StepEventKind = "tool-answered"
	ModelReasoned StepEventKind = "reasoning"
	// ModelCallStarted comes before each call of the model, ModelCallEnded after it, also when the call
	// fails (with Error); the pair shares an ID unique within Run.
	ModelCallStarted StepEventKind = "model-call-started"
	ModelCallEnded   StepEventKind = "model-call-ended"
)

// Usage is what a step consumed.
type Usage struct {
	InputTokens     int     `json:"input_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	CachedTokens    int     `json:"cached_tokens"`
	ReasoningTokens int     `json:"reasoning_tokens"`
	ToolCalls       int     `json:"tool_calls"`
	ToolErrors      int     `json:"tool_errors"`
	Cost            float64 `json:"cost"`
	// CostUnknown means at least one call had no price: Cost covers only the priced ones.
	CostUnknown  bool   `json:"cost_unknown,omitempty"`
	Model        string `json:"model,omitempty"`
	Provider     string `json:"provider,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	// ModelCalls are the calls to the model, the turns MaxSteps counts.
	ModelCalls int `json:"model_calls,omitempty"`
	// Estimated means that the tokens of at least one call were not reported and are counted by its texts.
	Estimated bool `json:"estimated,omitempty"`
}

// StepResult is the raw model output and its usage.
type StepResult struct {
	Output json.RawMessage
	Usage  Usage
	// ToolsEnded is why the model had no tools for its answer though the step has some: EndedSteps, EndedCalls,
	// EndedTokens or EndedRound; "" – it could have called one.
	ToolsEnded string
}

// Why a model has no tools any more.
const (
	EndedSteps  = "steps"  // MaxSteps
	EndedCalls  = "calls"  // MaxToolCalls
	EndedTokens = "tokens" // TokensMax: what is left is for the answer
	EndedRound  = "round"  // AnswerNow: it asked the same again
)

// ErrBudget means the next call of the model does not fit in what is left of StepRequest.TokensMax. Nothing repairs it.
type ErrBudget struct {
	Limit, Spent int
	// Needed is what the call and its answer would take at least, by an estimate.
	Needed int
	// After is the tool whose answer was read last, "" – the model called none.
	After string
}

func (e *ErrBudget) Error() string {
	text := fmt.Sprintf("the token limit of the run is reached: %d of %d are spent, the next call of the model takes about %d", e.Spent, e.Limit, e.Needed)
	if e.After != "" {
		text += "; last read: " + e.After
	}
	return text
}

// Attachment is a file the model sees. An image comes as bytes; a text file or the text of a PDF comes
// as Text, already clipped to the step budget. The driver chooses how its model gets them.
type Attachment struct {
	ID, Name, MediaType string
	Data                []byte
	Text                string
	// Pasted: a long text the person pasted into the message, and not a file.
	Pasted bool
}

// ErrRejected means the other side refused the request itself – a model (a file it cannot take, a
// request too large) or a channel (a message over its limit, a deleted thread): asking again gets the
// same answer, so the core does not repeat the step. A driver wraps it.
var ErrRejected = errors.New("the request was refused")

// ErrTimeout means the model did not answer in time: the gateway timed out, the stream broke after it
// started or went silent longer than the idle limit. A repeat of the same request is unlikely to help:
// the core retries the step at most once.
var ErrTimeout = errors.New("model timeout")

// ErrRateLimited means the model turned the call away because of a limit of its own: too many calls or tokens at
// once. The step is repeated like after any error of the other side.
var ErrRateLimited = errors.New("the limit of the model is reached")

// ErrNotConfigured means the installation has no driver for a port: the run cannot do this step at
// all, so the core fails it at once instead of repeating, as with ErrRejected. Missing names the
// settings that would turn the driver on.
type ErrNotConfigured struct {
	Port    string
	Missing []string
}

func (e *ErrNotConfigured) Error() string {
	if len(e.Missing) == 0 {
		return e.Port + " not configured"
	}
	return e.Port + " not configured: set " + strings.Join(e.Missing, ", ")
}

// NotConfigured returns the error of a driver that is off, if v is nil or a driver that says it is off.
// A driver answers NotConfigured with nil while it is on: a port may turn on without a restart.
func NotConfigured(port string, v any) (*ErrNotConfigured, bool) {
	switch d := v.(type) {
	case nil:
		return &ErrNotConfigured{Port: port}, true
	case interface{ NotConfigured() *ErrNotConfigured }:
		if e := d.NotConfigured(); e != nil {
			return e, true
		}
	}
	return nil, false
}

// NotConfiguredModel is the model driver of an installation without model settings: every step fails.
type NotConfiguredModel struct{ Missing []string }

func (m NotConfiguredModel) NotConfigured() *ErrNotConfigured {
	return &ErrNotConfigured{Port: "model", Missing: m.Missing}
}

func (m NotConfiguredModel) Run(context.Context, StepRequest) (StepResult, error) {
	return StepResult{}, m.NotConfigured()
}

// ChannelSettings turn the built-in chat driver on; an installation without channels misses them.
var ChannelSettings = []string{"CHARTER_MM_URL", "CHARTER_MM_TOKEN"}

// PortStatus says whether a port has a driver and, if not, which settings are missing.
type PortStatus struct {
	Configured bool     `json:"configured"`
	Missing    []string `json:"missing"`
}

// Status is what the installation runs with, for the platform.
type Status struct {
	Model    PortStatus `json:"model"`
	Tools    PortStatus `json:"tools"`
	Channels PortStatus `json:"channels"`
	Journal  struct {
		Store string `json:"store"`
	} `json:"journal"`
}

// StatusOf reads the status of a driver set.
func StatusOf(s Set) Status {
	port := func(name string, v any) PortStatus {
		if e, ok := NotConfigured(name, v); ok {
			return PortStatus{Missing: append([]string{}, e.Missing...)}
		}
		return PortStatus{Configured: true, Missing: []string{}}
	}
	var st Status
	st.Model, st.Tools = port("model", s.Model), port("tools", s.Tools)
	st.Channels = PortStatus{Configured: true, Missing: []string{}}
	if len(s.Channels) == 0 {
		st.Channels = PortStatus{Missing: append([]string{}, ChannelSettings...)}
	}
	st.Journal.Store = "postgres"
	if s.Journal != nil {
		st.Journal.Store = "postgres+clickhouse"
	}
	return st
}

// ModelStep runs one model call or a model loop with tools within the step budget. On an error Run
// still returns the usage of every call it made in this attempt; an error before the first call has
// zero usage.
type ModelStep interface {
	Run(ctx context.Context, req StepRequest) (StepResult, error)
}

// ToolDef describes a tool to the model: the name the model calls it by and its argument schema.
type ToolDef struct {
	// Name is the package name "ref.function".
	Name string `json:"name"`
	// Title is its name for people, when the server gives one.
	Title       string          `json:"-"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// ReadOnlyHint is what the server says of the function; a hint for people, never a decision.
	ReadOnlyHint bool `json:"read_only_hint,omitempty"`
}

// CallPath says how a function is called.
type CallPath string

const (
	// ViaLoop: by the model inside the step loop, without a draft.
	ViaLoop CallPath = "loop"
	// ViaAction: by the action of a scenario or a transition, through a draft.
	ViaAction CallPath = "action"
	// ViaEval: by the model in an evaluation; functions to read only.
	ViaEval CallPath = "eval"
	// ViaGather: by the core before the model, as spec.gather says; functions to read only.
	ViaGather CallPath = "gather"
)

// Gatherer is what a Tools may do besides: read for a run before its model. The answer comes whole, not cut to what a
// model takes; a failure is a *GatherError.
type Gatherer interface {
	Gather(ctx context.Context, s ToolScope, tool string, args json.RawMessage) (json.RawMessage, error)
}

// GatherError is a reading that failed: Kind says what to do about it, Text is for people.
type GatherError struct{ Kind, Text string }

func (e *GatherError) Error() string { return e.Kind + ": " + e.Text }

// Kinds of GatherError.
const (
	GatherUnavailable = "unavailable" // the system does not answer now: the only one asked again
	GatherDenied      = "denied"      // the key, the rights, the word of the owner
	GatherSpent       = "spent"       // the calls of the hour are used
	GatherBadAnswer   = "bad_answer"  // it answered, and not what the description says
)

// ToolScope is who calls a tool and why. The engine builds it; a model driver never sees it.
type ToolScope struct {
	// RunID is empty in an evaluation.
	RunID string
	// State is the stage of the run.
	State string
	// StageSeq is the open row of the stage, the step of tool events; 0 in an evaluation.
	StageSeq int64
	// Entry and Attempt are the entry into the stage and the attempt within it (run_steps).
	Entry, Attempt int
	Agent          string
	Scenario       string
	// Declared are the tools of the scenario ("ref.function" or "ref.*") on the loop and eval paths,
	// the action itself on the action path.
	Declared []string
	Via      CallPath
	// Approved: a person approved the draft of the action; an approval by a token does not count.
	Approved bool
	// ApprovalRequested: the scenario asks for an approval, the draft is yet to come.
	ApprovalRequested bool
	// Shadow: the run is in shadow, its functions change nothing: only the functions to read are called.
	Shadow bool
	// Live says whether a live run is still live, asked before every call with side effects of the loop;
	// nil – not asked.
	Live func(context.Context) (bool, error)
	// Initiator is the verified initiator of the run.
	Initiator string
	// Version is the version of the agent; in an evaluation, eval:<digest of the package>.
	Version string
	// Functions are the package scripts the scenario declares (script.<name>).
	Functions []ScriptFunction
	// Org, Owner and OwnerAdmin are the organization and the owner of the agent and whether the owner
	// has the platform role: the subject the entitlement tools.call is asked for (spec 021). Zero in
	// an evaluation and a check before a run: those are not runs.
	Org, Owner uuid.UUID
	OwnerAdmin bool
	// TrialOwner is the creator of the draft a trial goes on: its agent may not be published, so the accesses
	// to integrations count when this account entered them; "" – those of the owner of the agent.
	TrialOwner string
	// TrialObject is that draft: it has connections to systems of its own; "" – those of the agent.
	TrialObject string
	// Systems are the systems the version of the package describes itself.
	Systems ScopeSystems
	// Target is the key of the object of the event the run started by, TargetSource where that key came from
	// (tools.ActionNeed); "" – the caller named it or there is no event.
	Target, TargetSource string
	// Later are the values an action takes from the answers of the changes before it and does not have yet.
	Later []LaterValue
	// BeforeSend is the last word before a change of a system by a connection leaves: it checks the rights of
	// now and marks the call in one transaction. A change without it is refused.
	BeforeSend func(ctx context.Context, change json.RawMessage) error
	// Reads keeps the answers of the run; nil – nothing is kept (an action, a check before a run).
	Reads Reads
	// Refs: the model of the run is offered a function script with a reference argument; the answers are
	// kept whole and carry their number (spec 017).
	Refs bool
	// ReadsMax bounds the answers one call of a script gets by reference, together: the bound of what
	// a run keeps (CHARTER_RUN_SOURCES_MAX_BYTES).
	ReadsMax int
}

// ScopeSystems are systems of a package as the tools port knows them (integration.OwnSystems).
type ScopeSystems interface{ ScopeSystems() }

// ScriptFunction is a package script the model calls as a function script.<Name>: what a runner needs
// to run it, copied into the version when it is published.
type ScriptFunction struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	InputSchema json.RawMessage   `json:"input_schema,omitempty"`
	Runtime     string            `json:"runtime"`
	Argv        []string          `json:"argv,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Endpoints   []string          `json:"endpoints,omitempty"`
	// Integration is the integration of spec.integrations the script reads through; not with Endpoints.
	Integration string `json:"integration,omitempty"`
	// Access is that integration as the version has it: what the core checks the access against.
	Access *ScriptIntegration `json:"access,omitempty"`
	Limits ScriptLimits       `json:"limits"`
	// Skill and Path name the script: a skill of the agent and a path in its folder, or a path in the
	// package; Commit is the commit of a skill of a skill source.
	Skill  string `json:"skill,omitempty"`
	Path   string `json:"path"`
	Commit string `json:"commit,omitempty"`
	// Entry is the script within Files; Files are its folder.
	Entry  string       `json:"entry"`
	Files  []ScriptFile `json:"files"`
	Digest string       `json:"digest"`
	// FromPackage: the files are the package's own (its folder or a skill folder of it), not a skill
	// source's. A version a model wrote (published from an object) may not run them.
	FromPackage bool `json:"from_package,omitempty"`
	// FromObject: the version was published from an object.
	FromObject bool `json:"from_object,omitempty"`
	// Refs are the arguments of InputSchema that take a reference to an answer the run read (s<n>,
	// x-charter-ref): the script gets the answer as the file inputs/<argument> (spec 017).
	Refs []string `json:"refs,omitempty"`
}

// Generated says whether a model wrote the code: the package's own files of a version published from an
// object. It runs only as a function of an integration, in the pool of generated code (spec 019).
func (f ScriptFunction) Generated() bool { return f.FromPackage && f.FromObject }

// ScriptIntegration is an integration of the version a script reads through: the way the key goes in,
// the prefixes of its operations and their digest. The address and the key are the owner's access.
type ScriptIntegration struct {
	Name      string          `json:"name"`
	Auth      json.RawMessage `json:"auth"`
	Prefixes  []string        `json:"prefixes"`
	OpsDigest string          `json:"ops_digest"`
}

// ScriptFile is a text file of the folder of a script.
type ScriptFile struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// ScriptLimits are the limits a package names for a function; zero is the default of the installation.
type ScriptLimits struct {
	TimeoutMS   int64 `json:"timeout_ms,omitempty"`
	CPUMS       int64 `json:"cpu_ms,omitempty"`
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
	OutputBytes int64 `json:"output_bytes,omitempty"`
}

// ToolNote is a declared tool the step cannot use, with the reason the model and people see.
type ToolNote struct {
	Tool   string
	Reason string
}

// ToolList is what a step may call and what it may not, with reasons.
type ToolList struct {
	Defs        []ToolDef
	Unavailable []ToolNote
}

// DoneCall is a call with side effects an earlier attempt or entry of the stage made: Result when it
// was done, Failed when the tool answered with an error.
type DoneCall struct {
	Tool   string
	Args   string
	Result string
	Failed string
}

// Tools lists, checks and calls tools on behalf of an agent in a scope. Names are package names
// "ref.function". The core has one implementation, which decides what the scope may see and call.
type Tools interface {
	List(ctx context.Context, s ToolScope) (ToolList, error)
	// Check decides whether the tool may be called in the scope, without calling the server.
	Check(ctx context.Context, s ToolScope, tool string) error
	// Call checks and calls; a function with side effects goes with AtMostOnce.
	Call(ctx context.Context, s ToolScope, tool string, args json.RawMessage) (json.RawMessage, error)
	// For binds a scope: the handle a model driver gets in StepRequest.
	For(s ToolScope) ScopedTools
}

// AnswerNow is what a ScopedTools may tell the driver besides.
type AnswerNow interface {
	// AnswerNow says that the model goes round: it asked again what was just answered. The step offers it no more
	// tools, so its next words are the answer.
	AnswerNow() bool
}

// ScopedTools is the tools port with the scope bound by the engine.
type ScopedTools interface {
	List(ctx context.Context) (ToolList, error)
	Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error)
}

var (
	// ErrDenied means the tool is not visible in the scope by policy: final, never repeated.
	ErrDenied = errors.New("no access to the tool")
	// ErrOutcomeUnknown means a call with side effects may have been done: the core does not call
	// again, the run fails and people check by hand.
	ErrOutcomeUnknown = errors.New("tool call outcome unknown")
	// ErrNotConnected means no server serves the ref in this installation: final for the step.
	ErrNotConnected = errors.New("tool is not connected in this installation")
)

// Target says where a message goes: a channel and, if any, a thread in it.
type Target struct {
	System  string `json:"system,omitempty"`
	Channel string `json:"channel,omitempty"`
	Thread  string `json:"thread,omitempty"`
}

// Message is what an agent says to people.
type Message struct {
	RunID      string
	Agent      string
	Connection string
	ObjectKey  string
	Target     Target
	Text       string
	Data       json.RawMessage
	// Identities are the agent's accounts by system (spec.identities): a chat driver posts as the
	// agent's own bot when it has its credentials.
	Identities map[string]string
}

// MessageRef points at a delivered message.
type MessageRef struct {
	System string
	ID     string
}

// ApprovalRequest shows a draft with exact parameters and a deadline.
type ApprovalRequest struct {
	Message
	WaitID      string
	DraftID     string
	Fingerprint string
	// Action is exactly what goes when they agree: the arguments, or a list of them of a question about several changes.
	Action   json.RawMessage
	Deadline time.Time
	// Steps are the plan of a run that makes several changes, those that are done too: the waiting ones are asked about,
	// and people may leave out some. A channel that cannot offer it asks about all of them at once and gives Link.
	Steps []ApprovalStep
	// Link is the question in the interface; "" – the installation has no address for people.
	Link string
}

// States of a step a channel tells apart; every other one is not done.
const (
	StepWaiting = "waiting"
	StepDone    = "done"
)

// LaterValue is a value a change takes from the answer of a change before it.
type LaterValue struct {
	// Mark stands in the arguments in place of the value until it is known.
	Mark string `json:"mark"`
	// Arg is the argument it is in; Whole – it is the argument, not a piece of its text.
	Arg   string `json:"arg"`
	Whole bool   `json:"whole,omitempty"`
	// Step and Field say where it comes from, Function made that answer.
	Step     string `json:"step"`
	Field    string `json:"field"`
	Function string `json:"function"`
}

// ApprovalStep is a change a question is about.
type ApprovalStep struct {
	ID, Title string
	Args      json.RawMessage
	// Later are words for the marks in Args that stand for values a step before it gives: a mark never goes to people.
	Later map[string]string
	// Shown are the names of values of Args that say nothing by themselves, by argument: a channel shows both.
	Shown map[string]string
	// State is waiting, done or how else the step ended; Why says in words why it is not done or will not be.
	State, Why string
	Important  bool
}

// Channel talks to people.
type Channel interface {
	Post(ctx context.Context, m Message) (MessageRef, error)
	AskApproval(ctx context.Context, r ApprovalRequest) (MessageRef, error)
}

// Person is a person of a chat: ID is theirs for good, Login goes from hand to hand.
type Person struct{ ID, Login string }

// People is a Channel that knows the people of its chat and writes to one of them. The address of direct messages is
// of one bot and one person: another bot has another address for the same person, so the core remembers the person.
type People interface {
	// Server names the chat: the ids of people and channels mean something only within it.
	Server() string
	// ByLogin and Person are ErrNoPerson when the chat has no such person.
	ByLogin(ctx context.Context, login string) (Person, error)
	Person(ctx context.Context, id string) (Person, error)
	// Direct is the address of the direct messages with a person of the bot that writes: the own one of an agent with
	// these identities, else the common one. ErrRejected means the chat will not have them.
	Direct(ctx context.Context, person string, identities map[string]string) (string, error)
	// PersonOf says whose direct messages an address is; "" is a channel. ErrPlaceNotFound means that no bot can read
	// it, so nobody knows.
	PersonOf(ctx context.Context, channel string, identities map[string]string) (string, error)
}

// Place is a channel of a chat as people know it: Title is its name there, or the login of the person for direct
// messages.
type Place struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// PlaceFinder is a Channel that finds a channel by what people have at hand: a link to it or its name.
type PlaceFinder interface {
	// Find looks only where the common bot is. A channel that is not public is found only for a login that is in
	// it; whatever else is wrong is ErrPlaceNotFound, so the answer never says that such a channel is there. The
	// raw id of a channel comes back as it is, without a title: it is not looked up.
	Find(ctx context.Context, ref, login string) (Place, error)
	// Title is the name of a channel the caller has a right to already.
	Title(ctx context.Context, id string) (string, error)
	// Bot is the login of the common bot: whom people add to a channel.
	Bot(ctx context.Context) (string, error)
}

var (
	// ErrPlaceNotFound means the chat has no such channel for this person and the bot.
	ErrPlaceNotFound = errors.New("no such channel, or the bot is not in it")
	// ErrNoPerson means the chat has no such person.
	ErrNoPerson = errors.New("the chat has no such person")
	// ErrPlaceAmbiguous means several channels have this name: a link tells them apart.
	ErrPlaceAmbiguous = errors.New("several channels have this name")
)

// Incoming is a message a channel driver received for an agent.
type Incoming struct {
	Agent, Connection, Source string
	// Org is Listener.Org of the listener that took the message; empty – the core finds it by the agent
	Org          string `json:"-"`
	Conversation string
	MessageID    string
	Author       string
	// Account is the account of the author when the core knows it (people of the UI).
	Account string `json:"-"`
	// Token: the message came with a token and not from a person signed in, whoever owns it.
	Token bool `json:"-"`
	// Groups are the author's OIDC groups when the core knows them (people of the UI).
	Groups []string `json:"-"`
	Text   string
	// Files are ids of files the author uploaded for this message; Links are http(s) addresses they
	// attached. Only the web receiver of the core sets them.
	Files []string `json:",omitempty"`
	Links []string `json:",omitempty"`
	Reply Target
}

// Listener says that an agent hears messages through an account of a system: a channel driver
// listens as Account and hands messages to Agent under Connection and Source.
type Listener struct {
	System, Account           string
	Agent, Connection, Source string
	// Org is the organization of the agent, as the core names it: a driver hands it back in Incoming
	Org string
	// Places limits the listener to channels of the driver; empty means every place the account is in.
	Places []string
}

// ErrAway means the core cannot take the message now and will be able to: the driver keeps it and gives it again.
var ErrAway = errors.New("the core cannot take the message now")

// ErrForbidden means the author may not talk to the agent through this connection.
var ErrForbidden = errors.New("author may not talk to the agent through this connection")

// Inbox is the core side of receiving messages; the run engine implements it.
type Inbox interface {
	Listeners(ctx context.Context) ([]Listener, error)
	Converse(ctx context.Context, m Incoming) (runID string, duplicate bool, err error)
}

// Receiver is a channel driver that also receives messages. Receive blocks until ctx is done.
type Receiver interface {
	Receive(ctx context.Context, inbox Inbox) error
}

// Journal stores run records.
type Journal interface {
	Write(ctx context.Context, records []json.RawMessage) error
}

// Decision errors: the core refuses a decision on an approval for one of these reasons.
var (
	// ErrWaitClosed means the wait is resolved, expired or does not exist.
	ErrWaitClosed = errors.New("wait is not open")
	// ErrFingerprint means the approval does not match the draft parameters.
	ErrFingerprint = errors.New("fingerprint does not match the draft")
	// ErrSameApprover means the initiator tried to approve their own irreversible action.
	ErrSameApprover = errors.New("approver must differ from initiator")
	// ErrSuspended means the agent was switched off: the draft is cancelled, nothing is done.
	ErrSuspended = errors.New("agent is switched off")
	// ErrStepsChanged: the steps agreed to are not those the question leaves: people saw something else.
	ErrStepsChanged = errors.New("the steps agreed to are not those the question leaves")
	// ErrNotYours means a chat cannot tell that who pressed may answer: they answer in the interface.
	ErrNotYours = errors.New("this is answered in the interface")
)

// ErrNotSent means a tool call never reached the tool: repeating it cannot act twice.
// A driver wraps it around failures before the request leaves, such as a session that does not open.
var ErrNotSent = errors.New("request not sent")

// ErrRefused is a system that got the request and said no to it: nothing was done, and asking again gets the same
// answer. Only a client that knows the protocol of the system says so.
var ErrRefused = errors.New("the system refused")

// ErrKeyRefused is a server that refused the key of the installation (401 or 403): nothing was done, the core read the key
// again. It comes wrapped with ErrNotSent; an action repeats its step once, then fails.
var ErrKeyRefused = errors.New("the server refused the key")

// Unauthorized is an error of a backend that knows whether the server refused the key.
type Unauthorized interface{ Unauthorized() bool }

// ToolError is a tool that ran and reported a failure: a definite answer, not a lost one.
type ToolError struct{ Text string }

func (e *ToolError) Error() string { return "tool error: " + e.Text }

type atMostOnceKey struct{}

// AtMostOnce marks a tool call that must not be repeated when its outcome is unknown, such as an
// action with side effects. A driver may still repeat a call that was not sent.
func AtMostOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, atMostOnceKey{}, true)
}

// IsAtMostOnce says whether the call is marked with AtMostOnce.
func IsAtMostOnce(ctx context.Context) bool {
	v, _ := ctx.Value(atMostOnceKey{}).(bool)
	return v
}

type freshKey struct{}

// Fresh marks a list of functions that must be what the server shows now, not what it showed and said to keep.
func Fresh(ctx context.Context) context.Context { return context.WithValue(ctx, freshKey{}, true) }

// IsFresh says whether the list is marked with Fresh.
func IsFresh(ctx context.Context) bool {
	v, _ := ctx.Value(freshKey{}).(bool)
	return v
}

// Approvals is the core side of deciding on an approval request; the run engine implements it.
// A channel driver calls it when a person presses a button.
type Approvals interface {
	Resolve(ctx context.Context, waitID string, by Person, fingerprint string, approve bool) error
	// ResolveSteps agrees to some of the changes of a question and leaves out the rest: steps are those Preview leaves
	// waiting, else it is ErrStepsChanged.
	ResolveSteps(ctx context.Context, waitID string, by Person, fingerprint string, steps []string) error
	// Preview says what becomes of every change when only these steps are agreed to. What falls away with a step that is
	// left out is known here alone: a channel shows it and decides nothing. Nothing is written.
	Preview(ctx context.Context, waitID string, steps []string) ([]ApprovalStep, error)
}

// Callbacks is a driver that takes requests from its tool over HTTP (chat button presses and the like).
// The core serves the handler under /v1/drivers/<Name>/ without a bearer token: the driver checks
// its own signatures.
type Callbacks interface {
	Name() string
	Handler(a Approvals) http.Handler
}

// Event is one launch an event source delivered, in the core's terms.
type Event struct {
	// DeliveryID is unique per delivery: a repeated delivery of the same event is not run twice.
	DeliveryID string
	// Source names what sent the event, for the journal.
	Source string
	// ObjectKey is the business object the event is about: runs on one object share memory and idempotency.
	ObjectKey string
	// Initiator is the sender and a reference on its side (a group of alerts, an issue).
	Initiator, InitiatorRef string
	Payload                 json.RawMessage
	// Reply is where the answer goes, when the source knows it.
	Reply *Target
}

// Format splits a webhook of one tool into events. The connection names the format of an event source
// (connections/*.yml, triggers.<source>.receiver).
type Format interface {
	Name() string
	Split(r *http.Request, body []byte) ([]Event, error)
}

// Set is the set of drivers the core runs with.
type Set struct {
	Model ModelStep
	Tools Tools
	// Channels are the drivers that talk to people, by the logical system agents name in
	// spec.identities and that targets carry (chat).
	Channels map[string]Channel
	// DefaultChannels are where a message without a place goes, by the system of the channel.
	DefaultChannels map[string]string
	Journal         Journal
	// Formats are the webhook formats of event sources besides the built-in raw.
	Formats map[string]Format
}

// Channel returns the driver for the first system that has one, or the only channel driver when
// none of the systems is known (a run without identities in an installation with one chat).
func (s Set) Channel(systems ...string) (Channel, string) {
	for _, sys := range systems {
		if c, ok := s.Channels[sys]; ok && sys != "" {
			return c, sys
		}
	}
	if len(s.Channels) == 1 {
		for sys, c := range s.Channels {
			return c, sys
		}
	}
	return nil, ""
}
