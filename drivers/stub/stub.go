// Package stub provides in-memory drivers for tests and local runs without external tools.
package stub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charterhq/charter/drivers/alertmanager"
	"github.com/charterhq/charter/internal/driver"
)

// Model returns outputs from a script, one per call; the last one repeats.
type Model struct {
	mu      sync.Mutex
	Outputs []string
	// ToolsEnded is what every answer says of its tools (driver.StepResult).
	ToolsEnded string
	// Block, when set, makes the first call wait until the context is cancelled.
	Block bool
	// Cancelled counts calls that ended because their context was cancelled.
	Cancelled int
	Calls     int
	// Inputs are the step inputs in call order.
	Inputs []json.RawMessage
	// Now is the time each call was told, per call.
	Now []time.Time
	// Tools are the tools offered to the model, per call.
	Tools [][]string
	// Instructions are the instructions the model got, per call.
	Instructions []string
	// Schemas are the output schemas the model got, per call.
	Schemas []json.RawMessage
	// Spent are the tool calls of earlier attempts each call got (ToolCallsSpent), per call.
	Spent []int
	// SpentSteps are the model calls of earlier attempts each call got (ModelCallsSpent), per call.
	SpentSteps []int
	// Rejected are the rejected answers each call got with its feedback, per call.
	Rejected []json.RawMessage
	// Read are what earlier attempts read that each call got, per call.
	Read [][]driver.Source
	// Steps are what each call reports through Progress before it answers, per call.
	Steps [][]driver.StepEvent
	// Pause waits before an event of the kind, as the work it stands for would take; it waits even
	// when nobody listens to Progress.
	Pause map[driver.StepEventKind]time.Duration
	// Errors fail the calls in order, after their Steps, with the usage of the attempt; a nil entry
	// lets that call answer.
	Errors []error
	// Usage is what each call consumed instead of the fixed usage of the stub.
	Usage *driver.Usage
	// ToolCalls are the tools each call calls through the tools port of the step before it answers
	// (or fails with its entry of Errors). A call the port reports as unknown, not connected or not
	// configured stops the step with that error, as a model driver does.
	ToolCalls [][]ToolCall
	// Limits and SpentTokens are TokensMax and TokensSpent of every call.
	Limits, SpentTokens []int
	// ToolResults are what the tools answered, per call: the result or "error: <text>".
	ToolResults [][]string
	// Lists are the tool lists the steps got, per call with a tools port; Done are their AlreadyDone.
	Lists [][]driver.ToolNote
	Defs  [][]string
	Done  [][]driver.DoneCall
}

// ToolCall is one tool call a scripted model makes.
type ToolCall struct {
	Tool string
	Args string
}

// stops says the tools port ended the step: the model driver does not go on.
func stops(err error) bool {
	var nc *driver.ErrNotConfigured
	return errors.Is(err, driver.ErrOutcomeUnknown) || errors.Is(err, driver.ErrNotConnected) || errors.As(err, &nc)
}

// useTools lists the tools of the step and makes the scripted calls, as a model loop would.
func (m *Model) useTools(ctx context.Context, req driver.StepRequest, calls []ToolCall) error {
	if req.ToolPort == nil {
		return nil
	}
	m.mu.Lock()
	m.Done = append(m.Done, req.AlreadyDone)
	m.mu.Unlock()
	if len(req.Tools) > 0 {
		l, err := req.ToolPort.List(ctx)
		if err != nil {
			return fmt.Errorf("stub model: list tools: %w", err)
		}
		var names []string
		for _, d := range l.Defs {
			names = append(names, d.Name)
		}
		m.mu.Lock()
		m.Lists = append(m.Lists, l.Unavailable)
		m.Defs = append(m.Defs, names)
		m.mu.Unlock()
	}
	var results []string
	defer func() {
		m.mu.Lock()
		m.ToolResults = append(m.ToolResults, results)
		m.mu.Unlock()
	}()
	for _, c := range calls {
		args := json.RawMessage(c.Args)
		if c.Args == "" {
			args = json.RawMessage(`{}`)
		}
		res, err := req.ToolPort.Call(ctx, c.Tool, args)
		if err != nil {
			results = append(results, "error: "+err.Error())
			if stops(err) {
				return fmt.Errorf("stub model: %s: %w", c.Tool, err)
			}
			continue
		}
		results = append(results, string(res))
	}
	return nil
}

func (m *Model) Run(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
	m.mu.Lock()
	m.Calls++
	m.Inputs, m.Now = append(m.Inputs, req.Input), append(m.Now, req.Now)
	m.Tools = append(m.Tools, req.Tools)
	m.Instructions = append(m.Instructions, req.Instructions)
	m.Schemas = append(m.Schemas, req.OutputSchema)
	m.Spent = append(m.Spent, req.ToolCallsSpent)
	m.Limits, m.SpentTokens = append(m.Limits, req.TokensMax), append(m.SpentTokens, req.TokensSpent)
	m.Rejected = append(m.Rejected, req.Rejected)
	m.Read = append(m.Read, req.Sources)
	m.SpentSteps = append(m.SpentSteps, req.ModelCallsSpent)
	n := m.Calls
	block := m.Block && n == 1
	var steps []driver.StepEvent
	if n <= len(m.Steps) {
		steps = m.Steps[n-1]
	}
	out := "{}"
	if len(m.Outputs) > 0 {
		out = m.Outputs[min(n, len(m.Outputs))-1]
	}
	var fail error
	if n <= len(m.Errors) {
		fail = m.Errors[n-1]
	}
	var calls []ToolCall
	if n <= len(m.ToolCalls) {
		calls = m.ToolCalls[n-1]
	}
	usage := driver.Usage{InputTokens: 100, OutputTokens: 20, Model: "stub", Provider: "stub", FinishReason: "stop"}
	if m.Usage != nil {
		usage = *m.Usage
	}
	m.mu.Unlock()
	if block {
		<-ctx.Done()
		m.mu.Lock()
		m.Cancelled++
		m.mu.Unlock()
		return driver.StepResult{}, ctx.Err()
	}
	for _, ev := range steps {
		if d := m.Pause[ev.Kind]; d > 0 {
			select {
			case <-ctx.Done():
				return driver.StepResult{}, ctx.Err()
			case <-time.After(d):
			}
		}
		if req.Progress != nil {
			req.Progress(ev)
		}
	}
	if err := m.useTools(ctx, req, calls); err != nil {
		return driver.StepResult{Usage: usage}, err
	}
	if fail != nil {
		return driver.StepResult{Usage: usage}, fail
	}
	return driver.StepResult{Output: json.RawMessage(out), Usage: usage, ToolsEnded: m.ToolsEnded}, nil
}

// InputAt returns the input of the i-th call (0-based).
func (m *Model) InputAt(i int) json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i >= len(m.Inputs) {
		return nil
	}
	return m.Inputs[i]
}

// CallCount returns how many times the model was called.
// CancelCount is how many calls ended by a cancelled context.
func (m *Model) CancelCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Cancelled
}

func (m *Model) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Calls
}

// Tools records calls and the scopes they came in, and returns a fixed reference.
type Tools struct {
	mu      sync.Mutex
	Calls   []string
	Args    []string
	Defs    []driver.ToolDef
	Results map[string]string
	// Answers, when set, are returned per tool name and arguments ("tool {args}") before Results.
	Answers map[string]string
	Errors  map[string]string
	// Failures are returned one per call, in order, before Errors and Results apply.
	Failures map[string][]error
	// Deny makes Check and Call of a tool fail with this error before anything else.
	Deny map[string]error
	// ListErr fails every List.
	ListErr error
	// Scopes are the scopes of every List, Check and Call, in order.
	Scopes []driver.ToolScope
	// MaxResultBytes cuts an answer the model gets, as the limit of a server does; 0 – not cut.
	MaxResultBytes int
}

// Results, when set, are returned by Call per tool name instead of the fixed reference.
// Defs are what List returns; without them List echoes the declared names with an empty schema.
func (t *Tools) List(_ context.Context, s driver.ToolScope) (driver.ToolList, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Scopes = append(t.Scopes, s)
	if t.ListErr != nil {
		return driver.ToolList{}, t.ListErr
	}
	if t.Defs != nil {
		return driver.ToolList{Defs: t.Defs}, nil
	}
	defs := make([]driver.ToolDef, 0, len(s.Declared))
	for _, n := range s.Declared {
		defs = append(defs, driver.ToolDef{Name: n, InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	return driver.ToolList{Defs: defs}, nil
}

// Check records the scope and answers the error of Deny, if any.
func (t *Tools) Check(_ context.Context, s driver.ToolScope, tool string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Scopes = append(t.Scopes, s)
	return t.Deny[tool]
}

// For binds a scope.
func (t *Tools) For(s driver.ToolScope) driver.ScopedTools { return scoped{t: t, s: s} }

// Gather (driver.Gatherer) answers as Call does, whole.
func (t *Tools) Gather(_ context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	return t.answer(s, tool, args)
}

type scoped struct {
	t *Tools
	s driver.ToolScope
}

func (s scoped) List(ctx context.Context) (driver.ToolList, error) { return s.t.List(ctx, s.s) }
func (s scoped) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	return s.t.Call(ctx, s.s, tool, args)
}

// ScopeList returns the recorded scopes.
func (t *Tools) ScopeList() []driver.ToolScope {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]driver.ToolScope{}, t.Scopes...)
}

// Call answers as the guard would: the answer is kept by the reads of the scope and gets the form the
// model sees there (spec 017).
func (t *Tools) Call(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	res, err := t.answer(s, tool, args)
	if err != nil || s.Reads == nil {
		return res, err
	}
	return driver.Answer(ctx, s, driver.ReadCall{Tool: tool, Args: args}, res, t.MaxResultBytes), nil
}

func (t *Tools) answer(s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Scopes = append(t.Scopes, s)
	if err := t.Deny[tool]; err != nil {
		return nil, err
	}
	t.Calls = append(t.Calls, s.Agent+"/"+tool)
	t.Args = append(t.Args, string(args))
	if q := t.Failures[tool]; len(q) > 0 {
		t.Failures[tool] = q[1:]
		return nil, q[0]
	}
	if e, ok := t.Errors[tool]; ok {
		return nil, errors.New(e)
	}
	if r, ok := t.Answers[tool+" "+string(args)]; ok {
		return json.RawMessage(r), nil
	}
	if r, ok := t.Results[tool]; ok {
		return json.RawMessage(r), nil
	}
	return json.RawMessage(fmt.Sprintf(`{"ref":"stub-%d"}`, len(t.Calls))), nil
}

// Channel records posts and approval requests.
type Channel struct {
	mu        sync.Mutex
	Posts     []driver.Message
	Approvals []driver.ApprovalRequest
	// PostErr fails every post: the answer does not reach people.
	PostErr error
	// FailAt fails only the call of Post with this number (from 1) with FailErr: a channel that broke
	// once in the middle of an answer.
	FailAt  int
	FailErr error
	calls   int
	bot     string
}

// SetBot makes the common bot another one: the direct messages of people with it are others, "dm-<login>-of-<bot>",
// and it reads none of those of the bot before.
func (c *Channel) SetBot(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bot = "-of-" + name
}

func (c *Channel) of() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bot
}

func (c *Channel) Post(_ context.Context, m driver.Message) (driver.MessageRef, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.PostErr != nil {
		return driver.MessageRef{}, c.PostErr
	}
	if c.FailAt > 0 && c.calls == c.FailAt {
		return driver.MessageRef{}, c.FailErr
	}
	c.Posts = append(c.Posts, m)
	return driver.MessageRef{System: "stub", ID: fmt.Sprintf("post-%d", len(c.Posts))}, nil
}

func (c *Channel) AskApproval(_ context.Context, r driver.ApprovalRequest) (driver.MessageRef, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Approvals = append(c.Approvals, r)
	return driver.MessageRef{System: "stub", ID: fmt.Sprintf("approval-%d", len(c.Approvals))}, nil
}

// LastApproval returns the latest approval request, if any.
func (c *Channel) LastApproval() (driver.ApprovalRequest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.Approvals) == 0 {
		return driver.ApprovalRequest{}, false
	}
	return c.Approvals[len(c.Approvals)-1], true
}

// ApprovalRequests returns a copy of the approval requests so far.
func (c *Channel) ApprovalRequests() []driver.ApprovalRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]driver.ApprovalRequest(nil), c.Approvals...)
}

// PostCount returns how many messages were posted.
// PostCalls counts the calls of Post, failed ones included.
func (c *Channel) PostCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *Channel) PostCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.Posts)
}

// Journal keeps records in memory.
type Journal struct {
	mu      sync.Mutex
	Records []json.RawMessage
}

func (j *Journal) Write(_ context.Context, records []json.RawMessage) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Records = append(j.Records, records...)
	return nil
}

// Server is "stub:chat"; a person has the same id and login.
func (c *Channel) Server() string { return "stub:chat" }

// ByLogin is anybody.
func (c *Channel) ByLogin(_ context.Context, login string) (driver.Person, error) {
	return driver.Person{ID: login, Login: login}, nil
}

// Person is anybody.
func (c *Channel) Person(_ context.Context, id string) (driver.Person, error) {
	return driver.Person{ID: id, Login: id}, nil
}

// Direct is the direct messages with a person: "dm-<login>", see SetBot.
func (c *Channel) Direct(_ context.Context, person string, _ map[string]string) (string, error) {
	return "dm-" + person + c.of(), nil
}

// PersonOf is the login of "dm-<login>".
func (c *Channel) PersonOf(_ context.Context, channel string, _ map[string]string) (string, error) {
	login, _ := strings.CutPrefix(channel, "dm-")
	if login == channel {
		return "", nil
	}
	who, ours := strings.CutSuffix(login, c.of())
	if !ours || strings.Contains(who, "-of-") {
		return "", driver.ErrPlaceNotFound
	}
	return who, nil
}

// Closed are the channels Find gives only to the logins named, by name; Twins are names of several channels.
var (
	Closed = map[string][]string{"closed": {"jane.doe", "alice"}}
	Twins  = []string{"twins"}
)

// Find: "missing" is not there, a closed channel is there for its people, "#name" is the channel "name" with the
// title "Name of name", anything else is an id.
func (c *Channel) Find(_ context.Context, ref, login string) (driver.Place, error) {
	name, named := strings.CutPrefix(ref, "#")
	who, closed := Closed[name]
	switch {
	case !named:
		return driver.Place{ID: ref}, nil
	case name == "missing" || closed && !slices.Contains(who, login):
		return driver.Place{}, driver.ErrPlaceNotFound
	case slices.Contains(Twins, name):
		return driver.Place{}, driver.ErrPlaceAmbiguous
	}
	return driver.Place{ID: name, Title: "Name of " + name}, nil
}

// Title is "@login" of direct messages, "Name of <id>" of a channel.
func (c *Channel) Title(_ context.Context, id string) (string, error) {
	if login, ok := strings.CutPrefix(id, "dm-"); ok {
		return "@" + login, nil
	}
	return "Name of " + id, nil
}

// Bot is "charter".
func (c *Channel) Bot(context.Context) (string, error) { return "charter", nil }

// Set returns a full set of stub drivers.
func Set(m *Model) (driver.Set, *Tools, *Channel, *Journal) {
	t, c, j := &Tools{}, &Channel{}, &Journal{}
	return driver.Set{Model: m, Tools: t, Channels: map[string]driver.Channel{"chat": c}, Journal: j,
		Formats: map[string]driver.Format{"alertmanager": alertmanager.Format{}}}, t, c, j
}

// Count returns how many records were written.
func (j *Journal) Count() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.Records)
}

// CallList returns the recorded calls, "agent/function", in their order.
func (t *Tools) CallList() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, t.Calls...)
}

// CallCount returns how many tool calls were made.
func (t *Tools) CallCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.Calls)
}

// LastPost returns the latest posted message, if any.
func (c *Channel) LastPost() (driver.Message, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.Posts) == 0 {
		return driver.Message{}, false
	}
	return c.Posts[len(c.Posts)-1], true
}
