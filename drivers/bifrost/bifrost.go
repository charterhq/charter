// Package bifrost runs model steps through an OpenAI-compatible API: a Bifrost gateway or a provider
// called directly.
package bifrost

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tokens"
)

// Config of the driver. Classes maps a platform model class to a gateway model or alias.
type Config struct {
	URL string
	Key string
	// Direct means URL is the base address of a provider (with its version path, as in the OpenAI
	// SDK): requests go to URL/chat/completions without gateway headers. Otherwise URL is a Bifrost
	// gateway: URL/v1/chat/completions with x-bf-* attribution headers.
	Direct  bool
	Classes map[string]string
	// Default is the model for classes Classes does not name; empty means such classes fail.
	Default string
	// Params are extra request fields per class, e.g. max_tokens or reasoning settings.
	Params map[string]map[string]any
	// Prices price a call when the gateway does not return its cost, keyed by "provider/model",
	// "provider" or, for a direct provider that names none, the model. Without a price the call is
	// marked CostUnknown.
	Prices map[string]Price
	HTTP   *http.Client
	// Parallel is how many calls go at once; it sizes the connections kept open when HTTP is not given.
	Parallel int
	// IdleTimeout bounds how long a streamed answer may go without a data part; zero means 120 seconds.
	// The step's context bounds the whole call.
	IdleTimeout time.Duration
	// Mask masks the secrets of the installation in every request before it goes out: the model is a
	// channel like the journal. Nil sends requests as they are.
	Mask func(string) string
}

// Price is USD per million tokens.
type Price struct {
	Input       float64 `json:"input"`
	CachedInput float64 `json:"cached_input"`
	Output      float64 `json:"output"`
}

// cost of a call. Cached tokens are part of the input count and are priced at their own rate.
func (p Price) cost(u driver.Usage) float64 {
	cached := min(u.CachedTokens, u.InputTokens)
	return (float64(u.InputTokens-cached)*p.Input + float64(cached)*p.CachedInput + float64(u.OutputTokens)*p.Output) / 1e6
}

func (m *Model) price(provider, model string) (Price, bool) {
	if p, ok := m.cfg.Prices[provider+"/"+model]; ok {
		return p, true
	}
	if p, ok := m.cfg.Prices[provider]; ok && provider != "" {
		return p, true
	}
	if m.cfg.Direct {
		p, ok := m.cfg.Prices[model]
		return p, ok
	}
	return Price{}, false
}

// gatewayCost reads usage.cost, which the gateway returns either as a number or as {"total_cost": n},
// and only for some providers.
func gatewayCost(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	var o struct {
		TotalCost *float64 `json:"total_cost"`
	}
	if json.Unmarshal(raw, &o) == nil && o.TotalCost != nil {
		return *o.TotalCost, true
	}
	return 0, false
}

// Model is a driver.ModelStep backed by an OpenAI-compatible API.
type Model struct {
	cfg Config
}

// New returns a model driver.
func New(cfg Config) *Model {
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = 120 * time.Second
	}
	if cfg.HTTP == nil {
		// no whole-request timeout: a long answer streams for as long as parts keep coming
		// every step may ask the model at once, all at one address: their connections are kept for the next ask
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = max(cfg.Parallel, http.DefaultMaxIdleConnsPerHost)
		t.MaxIdleConns = max(cfg.Parallel, t.MaxIdleConns)
		cfg.HTTP = &http.Client{Transport: t}
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &Model{cfg: cfg}
}

// IdleTimeout is how long a streamed answer may go without a data part.
func (m *Model) IdleTimeout() time.Duration { return m.cfg.IdleTimeout }

// ErrNoTools means a step asks for tools but the core gave it no tools port.
var ErrNoTools = &driver.ErrNotConfigured{Port: "tools", Missing: []string{"an integrations file (agentctl integrations apply)"}}

// Default step budget of the tool loop when the package sets none.
const (
	defaultMaxSteps     = 8
	defaultMaxToolCalls = 20
	// extraCallsMost bounds the calls of the tools the core gives on its own in an attempt.
	extraCallsMost = 12
)

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatMessage struct {
	Role string `json:"role"`
	// Content is a string, or content parts when the message carries files.
	Content    any        `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type chatMsg struct {
	Content   string     `json:"content"`
	ToolCalls []toolCall `json:"tool_calls"`
	// Reasoning the model shares, under either name gateways use for it.
	Reasoning        string `json:"reasoning"`
	ReasoningContent string `json:"reasoning_content"`
}

type chatChoice struct {
	Message      chatMsg `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

type chatUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	Cost json.RawMessage `json:"cost"`
}

type chatResponse struct {
	Model       string       `json:"model"`
	Choices     []chatChoice `json:"choices"`
	Usage       chatUsage    `json:"usage"`
	ExtraFields struct {
		Provider string `json:"provider"`
	} `json:"extra_fields"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	// hasUsage says the answer reported its usage: without it tokens and cost are unknown.
	hasUsage bool
}

// fnName turns a package tool name into a function name models accept ([a-zA-Z0-9_-]).
func fnName(pkgName string) string { return strings.ReplaceAll(pkgName, ".", "__") }

// Run makes one model call, or runs the model with tools until it answers, within the step budget.
// It returns the JSON the model produced.
func (m *Model) Run(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
	model, ok := m.cfg.Classes[req.ModelClass]
	if !ok && m.cfg.Default != "" {
		model, ok = m.cfg.Default, true
	}
	if !ok {
		return driver.StepResult{}, fmt.Errorf("bifrost driver: no model for class %q", req.ModelClass)
	}

	system := req.Instructions
	if len(req.OutputSchema) > 0 {
		system += "\n\nReturn only one JSON object that matches this JSON Schema:\n" + string(req.OutputSchema)
	}
	var tools []map[string]any
	byFn := map[string]string{}
	var unavailable []driver.ToolNote
	if len(req.Tools) > 0 {
		if req.ToolPort == nil {
			return driver.StepResult{}, ErrNoTools
		}
		l, err := req.ToolPort.List(ctx)
		if err != nil {
			return driver.StepResult{}, fmt.Errorf("bifrost: tools: %w", err)
		}
		unavailable = l.Unavailable
		count := map[string]int{}
		for _, d := range l.Defs {
			count[fnName(d.Name)]++
		}
		for _, d := range l.Defs {
			fn := fnName(d.Name)
			if count[fn] > 1 {
				// two tools the model would call by one name: neither is offered
				unavailable = append(unavailable, driver.ToolNote{Tool: d.Name, Reason: "name clash"})
				continue
			}
			byFn[fn] = d.Name
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": fn, "description": d.Description, "parameters": d.InputSchema,
			}})
		}
	}
	pre := clock(req.Now) + preamble(unavailable, req.AlreadyDone, req.Sources)
	msgs := []chatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: userContent(req, pre)},
	}
	// added is what the next call adds to the conversation, for people reading the run
	added := []driver.CallMessage{{Role: "user", Source: driver.SourceInput, Text: pre + string(req.Input), Files: callFiles(req)}}
	if len(req.Feedback) > 0 {
		if len(req.Rejected) > 0 {
			msgs = append(msgs, chatMessage{Role: "assistant", Content: string(req.Rejected)})
			added = append(added, driver.CallMessage{Role: "assistant", Source: driver.SourceModel, Text: string(req.Rejected)})
		}
		text := "The previous answer failed validation:\n- " + strings.Join(req.Feedback, "\n- ") + "\nReturn the corrected JSON only."
		msgs = append(msgs, chatMessage{Role: "user", Content: text})
		added = append(added, driver.CallMessage{Role: "user", Source: driver.SourceFeedback, Text: text})
	}

	maxSteps, maxCalls := req.MaxSteps, req.MaxToolCalls
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	if maxCalls <= 0 {
		maxCalls = defaultMaxToolCalls
	}
	if len(tools) == 0 {
		maxSteps = 1
	}

	var usage driver.Usage
	// the budget is of the run: what earlier attempts called is spent already
	maxCalls -= req.ToolCallsSpent
	maxSteps = max(maxSteps-req.ModelCallsSpent, 1)
	next := sizeOf(msgs, tools) // what the next call takes in
	last := ""                  // the tool that answered last
	own := 0                    // calls of the tools the core gives on its own
	ended := ""                 // why the model has no tools any more
	for step := 1; ; step++ {
		// The last step and an exhausted call budget leave the model no tools: it must answer.
		theirs := step < maxSteps && usage.ToolCalls-own < maxCalls
		extra := len(req.Extra) > 0 && step < maxSteps+req.ExtraSteps && own < extraCallsMost
		offer := len(tools) > 0 && (theirs || extra)
		round := false
		if n, ok := req.ToolPort.(driver.AnswerNow); ok && n.AnswerNow() {
			offer, round = false, true
		}
		dear := false
		if req.TokensMax > 0 {
			spent := req.TokensSpent + usage.InputTokens + usage.OutputTokens
			if spent+next+answerRoom > req.TokensMax {
				return driver.StepResult{Usage: usage}, &driver.ErrBudget{Limit: req.TokensMax, Spent: spent, Needed: next + answerRoom, After: last}
			}
			// a reading is sent again with everything before it: there has to be room for that call too
			if dear = offer && spent+2*(next+answerRoom) > req.TokensMax; dear {
				offer = false
			}
		}
		if len(tools) > 0 && !offer {
			// a model that is not told goes on to call, and writes the call as its answer
			why := driver.EndedSteps
			switch {
			case round:
				why = driver.EndedRound
			case dear:
				why = driver.EndedTokens
			case step < maxSteps:
				why = driver.EndedCalls
			}
			text := lastWord(why)
			msgs, ended = tell(msgs, text), why
			added = append(added, driver.CallMessage{Role: "user", Source: driver.SourceCore, Text: text})
		}
		id := fmt.Sprintf("model-%d", step)
		progress(req, driver.StepEvent{Kind: driver.ModelCallStarted, ID: id, At: time.Now(), Call: &driver.ModelCall{Messages: added}})
		added = nil
		cr, started, err := m.call(ctx, req, model, msgs, tools, offer)
		if err != nil {
			ended := &driver.ModelCall{}
			if started {
				// the answer began and broke: the call was made and cost something nobody reported
				call := m.callUsage(cr, next)
				addUsage(&usage, call)
				ended.Usage = call
			}
			progress(req, driver.StepEvent{Kind: driver.ModelCallEnded, ID: id, Error: err.Error(), Cause: err, At: time.Now(), Call: ended})
			return driver.StepResult{Usage: usage}, err
		}
		call := m.callUsage(cr, next)
		addUsage(&usage, call)
		choice := cr.Choices[0]
		reasoning := cmp.Or(choice.Message.Reasoning, choice.Message.ReasoningContent)
		progress(req, driver.StepEvent{Kind: driver.ModelCallEnded, ID: id, At: time.Now(),
			Call: &driver.ModelCall{Usage: call, Response: response(choice.Message.Content, reasoning, choice.Message.ToolCalls, byFn)}})
		if reasoning != "" {
			progress(req, driver.StepEvent{Kind: driver.ModelReasoned, ID: fmt.Sprintf("reasoning-%d", step), Text: reasoning})
		}
		if len(choice.Message.ToolCalls) == 0 || !offer {
			out := extractJSON(choice.Message.Content)
			return driver.StepResult{Output: json.RawMessage(out), Usage: usage, ToolsEnded: ended}, nil
		}
		msgs = append(msgs, chatMessage{Role: "assistant", Content: choice.Message.Content, ToolCalls: choice.Message.ToolCalls})
		next = call.InputTokens + call.OutputTokens - call.ReasoningTokens // the thoughts are not sent again
		most := 0                                                          // the largest answer of this round
		for _, tc := range choice.Message.ToolCalls {
			limit, full := maxCalls+own, false
			if req.TokensMax > 0 && most > 0 {
				// several readings at once: another like the largest would leave no room for the answer
				full = req.TokensSpent+usage.InputTokens+usage.OutputTokens+next+most+answerRoom > req.TokensMax
			}
			if slices.Contains(req.Extra, byFn[tc.Function.Name]) {
				limit = usage.ToolCalls
				if own < extraCallsMost {
					limit, own = math.MaxInt, own+1
				}
			} else if !theirs {
				limit = 0
			}
			res, stop := m.runTool(ctx, req, byFn, tc, &usage, limit, full)
			if stop != nil {
				return driver.StepResult{Usage: usage}, stop
			}
			msgs = append(msgs, chatMessage{Role: "tool", ToolCallID: tc.ID, Content: res})
			added = append(added, driver.CallMessage{Role: "tool", Source: driver.SourceTool, ToolCallID: tc.ID, Text: res})
			size := tokens.Of(res)
			next += size
			if !full {
				most, last = max(most, size), byFn[tc.Function.Name]
			}
		}
	}
}

// lastWord tells the model that it has no tools any more and answers now. What it did not read is to be said where people
// see it: left to itself a model says so in a field nobody shows.
func lastWord(why string) string {
	reason := map[string]string{driver.EndedSteps: "the limit of steps is reached", driver.EndedCalls: "the limit of tool calls is reached",
		driver.EndedTokens: "the limit of tokens is reached",
		driver.EndedRound:  "the same call was repeated"}[why]
	return "No more tool calls in this run: " + reason + ". Answer now from what you have, in the required form. " +
		"If something you needed was not read, say what is missing, in every text of the answer that people will read too: they see nothing else. " +
		"If you have everything, answer as usual."
}

// tell adds words of the user to the conversation: to its last message when that is of the user too, for some models
// take no two in a row.
func tell(msgs []chatMessage, text string) []chatMessage {
	last := &msgs[len(msgs)-1]
	if said, ok := last.Content.(string); ok && last.Role == "user" {
		last.Content = said + "\n\n" + text
		return msgs
	}
	return append(msgs, chatMessage{Role: "user", Content: text})
}

// clock tells the model the time its run came, nothing when the run gives none.
func clock(now time.Time) string {
	if now.IsZero() {
		return ""
	}
	return "Now: " + now.Format("Monday, 2006-01-02 15:04 -07:00") + "\n\n"
}

// preamble opens the first user message: tools the step cannot use and calls with side effects earlier
// attempts made, so the model does not repeat what is done.
func preamble(unavailable []driver.ToolNote, done []driver.DoneCall, read []driver.Source) string {
	var b strings.Builder
	if len(unavailable) > 0 {
		parts := make([]string, 0, len(unavailable))
		for _, n := range unavailable {
			parts = append(parts, n.Tool+" ("+n.Reason+")")
		}
		b.WriteString("Unavailable tools in this step: " + strings.Join(parts, ", ") + "\n")
	}
	var did, failed []string
	for _, d := range done {
		if d.Failed != "" {
			failed = append(failed, fmt.Sprintf("- %s %s: failed earlier: %s", d.Tool, d.Args, d.Failed))
		} else {
			did = append(did, fmt.Sprintf("- %s %s -> %s", d.Tool, d.Args, d.Result))
		}
	}
	if len(did) > 0 {
		b.WriteString("Already done in this run (do not repeat):\n" + strings.Join(did, "\n") + "\n")
	}
	if len(failed) > 0 {
		b.WriteString("Failed earlier in this run (may be repeated):\n" + strings.Join(failed, "\n") + "\n")
	}
	var whole, bare []string
	for _, s := range read {
		note := ""
		if s.Cut {
			note = " (cut)"
		}
		line := fmt.Sprintf("- %s %s%s -> %s", s.Tool, s.Args, note, s.Text)
		if s.Bare {
			bare = append(bare, line)
		} else {
			whole = append(whole, line)
		}
	}
	if len(whole) > 0 {
		b.WriteString("Already read in this run (do not call again for the same; the answers as you got them):\n" + strings.Join(whole, "\n") + "\n")
	}
	if len(bare) > 0 {
		b.WriteString("Read earlier in this run, but the texts are not repeated here (call again with the same arguments before an answer that needs them; never say that there was no text):\n" + strings.Join(bare, "\n") + "\n")
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

// stops says the tools port ended the step: an unknown outcome, a ref without a server, no tools.
func stops(err error) bool {
	var nc *driver.ErrNotConfigured
	return errors.Is(err, driver.ErrOutcomeUnknown) || errors.Is(err, driver.ErrNotConnected) || errors.As(err, &nc)
}

// runTool executes one call the model asked for and returns what the model gets back.
// Failures go back to the model as text: it may fix the arguments or answer without the tool. A failure
// the port says ends the step comes back as the error, and the loop stops.
func (m *Model) runTool(ctx context.Context, req driver.StepRequest, byFn map[string]string, tc toolCall, usage *driver.Usage, maxCalls int, full bool) (string, error) {
	args := json.RawMessage(tc.Function.Arguments)
	if len(strings.TrimSpace(tc.Function.Arguments)) == 0 {
		args = json.RawMessage("{}")
	}
	shown := args // what people see; broken arguments still go to the tool as the model wrote them
	if !json.Valid(shown) {
		shown, _ = json.Marshal(map[string]string{"raw": tc.Function.Arguments})
	}
	name, ok := byFn[tc.Function.Name]
	if !ok {
		// a name the step did not offer goes to the port by its package name, which refuses it
		name = strings.Replace(tc.Function.Name, "__", ".", 1)
	}
	progress(req, driver.StepEvent{Kind: driver.ToolCalled, ID: tc.ID, Tool: name, Input: shown, At: time.Now()})
	// a refused call never runs and does not count against the budget, but people see it failed
	refuse := func(text string) string {
		usage.ToolErrors++
		progress(req, driver.StepEvent{Kind: driver.ToolAnswered, ID: tc.ID, Tool: name, Error: text, At: time.Now()})
		return "error: " + text
	}
	if req.ToolPort == nil {
		return refuse(fmt.Sprintf("tool %q is not available in this step", name)), nil
	}
	if full {
		return refuse("not read: the token limit of the run leaves no room for it, answer with what you have"), nil
	}
	if usage.ToolCalls >= maxCalls {
		return refuse("tool call budget of the run is spent, answer with what you have"), nil
	}
	if ok {
		usage.ToolCalls++
	}
	res, err := req.ToolPort.Call(ctx, name, args)
	switch {
	case err == nil:
		progress(req, driver.StepEvent{Kind: driver.ToolAnswered, ID: tc.ID, Tool: name, Output: res, At: time.Now()})
		return string(res), nil
	case stops(err):
		usage.ToolErrors++
		progress(req, driver.StepEvent{Kind: driver.ToolAnswered, ID: tc.ID, Tool: name, Error: err.Error(), At: time.Now()})
		return "", fmt.Errorf("bifrost: %s: %w", name, err)
	case errors.Is(err, driver.ErrDenied):
		return refuse(fmt.Sprintf("tool %q is not available in this step", name)), nil
	case errors.Is(err, driver.ErrNotSent):
		return refuse("not sent, try later: " + err.Error()), nil
	}
	return refuse(err.Error()), nil
}

// progress tells the run what the step did, when someone listens.
func progress(req driver.StepRequest, ev driver.StepEvent) {
	if req.Progress != nil {
		req.Progress(ev)
	}
}

// answerRoom is how many tokens an answer needs at least.
const answerRoom = 1_000

// sizeOf estimates the tokens of a request.
func sizeOf(msgs []chatMessage, tools []map[string]any) int {
	n := 0
	for _, msg := range msgs {
		switch c := msg.Content.(type) {
		case string:
			n += tokens.Of(c)
		case []map[string]any:
			for _, part := range c {
				if text, ok := part["text"].(string); ok {
					n += tokens.Of(text)
				} else {
					n += tokens.Image
				}
			}
		}
	}
	if len(tools) > 0 {
		b, _ := json.Marshal(tools)
		n += tokens.Of(string(b))
	}
	return n
}

// callUsage is what one call consumed, priced by the gateway, else by the configured prices. A call nobody reported
// the usage of is counted by its texts: sent is the estimate of what went in.
func (m *Model) callUsage(cr chatResponse, sent int) driver.Usage {
	call := driver.Usage{
		InputTokens:     cr.Usage.PromptTokens,
		OutputTokens:    cr.Usage.CompletionTokens,
		CachedTokens:    cr.Usage.PromptTokensDetails.CachedTokens,
		ReasoningTokens: cr.Usage.CompletionTokensDetails.ReasoningTokens,
		Model:           cr.Model,
		Provider:        cr.ExtraFields.Provider,
		ModelCalls:      1,
	}
	if len(cr.Choices) > 0 {
		call.FinishReason = cr.Choices[0].FinishReason
	}
	if !cr.hasUsage {
		// no usage reported: a price of zero tokens would say the call was free
		call.CostUnknown, call.Estimated, call.InputTokens = true, true, sent
		if len(cr.Choices) > 0 {
			said := cr.Choices[0].Message
			call.ReasoningTokens = tokens.Of(cmp.Or(said.Reasoning, said.ReasoningContent))
			call.OutputTokens = tokens.Of(said.Content) + call.ReasoningTokens
			for _, tc := range said.ToolCalls {
				call.OutputTokens += tokens.Of(tc.Function.Name + tc.Function.Arguments)
			}
		}
	} else if c, ok := gatewayCost(cr.Usage.Cost); ok {
		call.Cost = c
	} else if p, ok := m.price(call.Provider, call.Model); ok {
		call.Cost = p.cost(call)
	} else {
		call.CostUnknown = true
	}
	return call
}

// addUsage adds a call to the usage of the step; the model, provider and finish reason are the last call's.
func addUsage(u *driver.Usage, call driver.Usage) {
	u.InputTokens += call.InputTokens
	u.OutputTokens += call.OutputTokens
	u.CachedTokens += call.CachedTokens
	u.ReasoningTokens += call.ReasoningTokens
	u.ModelCalls += call.ModelCalls
	u.Cost += call.Cost
	u.CostUnknown = u.CostUnknown || call.CostUnknown
	u.Estimated = u.Estimated || call.Estimated
	u.Model, u.Provider, u.FinishReason = call.Model, call.Provider, call.FinishReason
}

// call makes one chat completion request and reads the answer as a stream. started says a part of the
// answer arrived: a call that breaks after that was made and cost something.
func (m *Model) call(ctx context.Context, req driver.StepRequest, model string, msgs []chatMessage, tools []map[string]any, offer bool) (chatResponse, bool, error) {
	body := map[string]any{
		"model":    model,
		"messages": msgs,
		// a stream keeps the gateway waiting while parts come, instead of cutting a long answer
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if len(tools) > 0 {
		// Tools stay in every request of the loop (stable prompt prefix for the gateway cache);
		// tool_choice says whether the model may still call them.
		body["tools"] = tools
		if offer {
			body["tool_choice"] = "auto"
		} else {
			body["tool_choice"] = "none"
		}
	}
	if !offer {
		// Only when the model must answer: with tools on offer the JSON mode makes some models write the
		// call as the JSON of the answer instead of calling. The schema is in the instructions either way.
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	// Platform defaults for the class first, then the agent's own parameters from its package.
	for k, v := range m.cfg.Params[req.ModelClass] {
		body[k] = v
	}
	for k, v := range req.Params {
		switch k {
		case "temperature", "top_p", "seed":
			body[k] = v
		case "max_output_tokens", "max_tokens":
			body["max_tokens"] = v
		case "reasoning":
			body["reasoning_effort"] = v
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return chatResponse{}, false, err
	}
	if m.cfg.Mask != nil {
		// a form of a secret is masked as text: [masked] keeps the JSON of the request valid
		payload = []byte(m.cfg.Mask(string(payload)))
	}

	url := m.cfg.URL + "/v1/chat/completions"
	if m.cfg.Direct {
		url = m.cfg.URL + "/chat/completions"
	}
	// The idle timer cuts a stream whose parts stop coming; the step's context bounds the whole call,
	// the wait for the headers included (a server that ignores stream sends them only with the answer).
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := m.cfg.IdleTimeout

	hreq, err := http.NewRequestWithContext(cctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return chatResponse{}, false, err
	}
	hreq.Header.Set("Authorization", "Bearer "+m.cfg.Key)
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	if !m.cfg.Direct {
		// Attribution of the call to the run in gateway logs.
		hreq.Header.Set("x-bf-session-id", req.RunID)
		hreq.Header.Set("x-bf-lh-agent", req.Agent)
		hreq.Header.Set("x-bf-lh-scenario", req.Scenario)
	}
	if req.Traceparent != "" {
		hreq.Header.Set("traceparent", req.Traceparent)
	}

	resp, err := m.cfg.HTTP.Do(hreq)
	if err != nil {
		return chatResponse{}, false, m.broken(ctx, cctx, err, false)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return chatResponse{}, false, statusError(resp.StatusCode, raw)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		timer := time.AfterFunc(idle, func() { cancel(errIdle) })
		defer timer.Stop()
		cr, started, err := readStream(resp.Body, func() { timer.Reset(idle) })
		if err != nil {
			return cr, started, m.broken(ctx, cctx, err, started)
		}
		if len(cr.Choices[0].Message.Content) == 0 && len(cr.Choices[0].Message.ToolCalls) == 0 && cr.Choices[0].FinishReason == "" {
			return cr, started, errors.New("bifrost: stream has no answer")
		}
		return cr, started, nil
	}
	// A server that ignores stream answers whole: the idle limit does not apply, the step's context does.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxStream))
	if err != nil {
		return chatResponse{}, false, m.broken(ctx, cctx, err, false)
	}
	var cr chatResponse
	if err := json.Unmarshal(raw, &cr); err != nil {
		return chatResponse{}, false, fmt.Errorf("bifrost: undecodable response: %.200s", raw)
	}
	cr.hasUsage = cr.Usage.PromptTokens+cr.Usage.CompletionTokens > 0 || len(cr.Usage.Cost) > 0
	if len(cr.Choices) == 0 {
		return chatResponse{}, false, errors.New("bifrost: response has no choices")
	}
	return cr, false, nil
}

// errIdle is the cause of a call cut by the idle timer.
var errIdle = errors.New("no data from the model")

// broken classifies a failed call. The step's own context ending (a stop, a shutdown, the step limit) is
// that context's error, not a model timeout; the idle timer and a stream that broke after it started are
// model timeouts; anything before the answer started is a transient failure.
func (m *Model) broken(parent, cctx context.Context, err error, started bool) error {
	if perr := parent.Err(); perr != nil {
		return fmt.Errorf("bifrost: %w", perr)
	}
	if errors.Is(context.Cause(cctx), errIdle) {
		return fmt.Errorf("bifrost: no data for %s: %w", m.cfg.IdleTimeout, driver.ErrTimeout)
	}
	if started || errors.Is(err, errBrokenStream) {
		return fmt.Errorf("%w: %w", err, driver.ErrTimeout)
	}
	return fmt.Errorf("bifrost: %w", err)
}

// statusError classifies an answer that is not 200 by its code; the body, JSON or not, only explains it.
func statusError(code int, raw []byte) error {
	msg := fmt.Sprintf("%.200s", raw)
	var e chatResponse
	if json.Unmarshal(raw, &e) == nil && e.Error != nil {
		msg = e.Error.Message
	}
	switch code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		// the request itself is refused (a file the model cannot take, too much input): asking again won't help
		return fmt.Errorf("bifrost: HTTP %d: %s: %w", code, msg, driver.ErrRejected)
	case http.StatusGatewayTimeout:
		return fmt.Errorf("bifrost: HTTP %d: %s: %w", code, msg, driver.ErrTimeout)
	case http.StatusTooManyRequests:
		return fmt.Errorf("bifrost: HTTP %d: %s: %w", code, msg, driver.ErrRateLimited)
	}
	return fmt.Errorf("bifrost: HTTP %d: %s", code, msg)
}

// userContent is the preamble and the input, followed by the attached files: images as data URLs, texts
// in a file tag with the name and type, so the model can tell files apart and from the input.
func userContent(req driver.StepRequest, pre string) any {
	if len(req.Attachments) == 0 {
		return pre + string(req.Input)
	}
	parts := []map[string]any{{"type": "text", "text": pre + string(req.Input)}}
	for _, a := range req.Attachments {
		if len(a.Data) > 0 {
			parts = append(parts,
				map[string]any{"type": "text", "text": fmt.Sprintf("<file id=%q name=%q type=%q/>", a.ID, a.Name, a.MediaType)},
				map[string]any{"type": "image_url", "image_url": map[string]string{
					"url": "data:" + a.MediaType + ";base64," + base64.StdEncoding.EncodeToString(a.Data)}})
			continue
		}
		parts = append(parts, map[string]any{"type": "text",
			"text": fmt.Sprintf("<file id=%q name=%q type=%q%s>\n%s\n</file>", a.ID, a.Name, a.MediaType, pastedMark(a), endTag.ReplaceAllString(a.Text, `<\$1`))})
	}
	return parts
}

func pastedMark(a driver.Attachment) string {
	if a.Pasted {
		return ` pasted="true"`
	}
	return ""
}

// endTag is what would end the tag of a file inside its text.
var endTag = regexp.MustCompile(`(?i)<(/\s*file)`)

// callFiles names the attached files the input message carries, without their bytes.
func callFiles(req driver.StepRequest) []driver.CallFile {
	var files []driver.CallFile
	for _, a := range req.Attachments {
		files = append(files, driver.CallFile{ID: a.ID, Name: a.Name, MediaType: a.MediaType})
	}
	return files
}

// response is the model's answer in the neutral form of the port, tools by their package names.
func response(content, reasoning string, calls []toolCall, byFn map[string]string) *driver.CallMessage {
	msg := &driver.CallMessage{Role: "assistant", Source: driver.SourceModel, Text: content, Reasoning: reasoning}
	for _, tc := range calls {
		name, ok := byFn[tc.Function.Name]
		if !ok {
			name = strings.Replace(tc.Function.Name, "__", ".", 1)
		}
		in := json.RawMessage(tc.Function.Arguments)
		if len(strings.TrimSpace(tc.Function.Arguments)) == 0 {
			in = json.RawMessage("{}")
		} else if !json.Valid(in) {
			in, _ = json.Marshal(map[string]string{"raw": tc.Function.Arguments})
		}
		msg.ToolCalls = append(msg.ToolCalls, driver.CallTool{ID: tc.ID, Tool: name, Input: in})
	}
	return msg
}

// extractJSON strips a markdown code fence around the answer, or the words around its one object.
// Whatever remains goes to schema validation as is.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	if json.Valid([]byte(s)) {
		return s
	}
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i && json.Valid([]byte(s[i:j+1])) {
		return s[i : j+1]
	}
	// Not JSON: wrap as a JSON string so the run record stays valid JSON and validation reports it.
	b, _ := json.Marshal(s)
	return string(b)
}
