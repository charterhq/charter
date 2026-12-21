package tools

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/schema"
)

// Events of package scripts. They are written every time, not once per attempt: a limit hit twice is
// two facts.
const (
	EventScriptCall          = "tool.script_call"
	EventScriptLimit         = "tool.script_limit"
	EventScriptBusy          = "tool.script_busy"
	EventScriptRunnerMissing = "tool.script_runner_missing"
	EventScriptAborted       = "tool.script_aborted"
	EventScriptDenied        = "tool.script_denied"
	EventScriptNet           = "tool.script_net"
)

// Reasons a script call is refused before it is queued.
const (
	ReasonSourceObject = "source_object"
	// ReasonGeneratedOff: a model wrote a function of an integration and the installation has no pool of
	// generated code (owners.generated_pool).
	ReasonGeneratedOff    = "generated_off"
	ReasonNoPool          = "no_pool"
	ReasonEndpointUnknown = "endpoint_unknown"
)

// Scripts runs package scripts: a queue of calls the runners take (internal/scripts).
type Scripts interface {
	// Call runs a script for the scope with checked arguments and returns its outcome. An error is a
	// failure of the core (the database), not of the script.
	Call(ctx context.Context, s driver.ToolScope, fn driver.ScriptFunction, args json.RawMessage, inputs []ScriptInput) (ScriptOutcome, error)
	// MaxArgs bounds the arguments of a call.
	MaxArgs() int64
}

// ScriptInput is an answer the run read that a call gets as the file inputs/<Name> (spec 017): the
// argument Name referred to it as Ref.
type ScriptInput struct {
	Name, Ref string
	SHA256    []byte
	Text      []byte
}

// ScriptOutcome is how a call ended. Failure is empty on success; otherwise a code of contracts/package.md
// (exit, limit, busy, runner_missing, aborted) and Text is what the model reads.
type ScriptOutcome struct {
	Output  json.RawMessage
	Failure string
	Text    string
	// Events are journal events of the call: kind and fields.
	Events []ScriptEvent
}

// ScriptEvent is an event of a script call.
type ScriptEvent struct {
	Kind string
	Data map[string]any
}

// SetScripts gives the guard the queue of script calls; nil turns scripts off.
func (g *Guard) SetScripts(s Scripts) { g.cfg.Scripts = s }

func isScript(tool string) bool {
	ref, _ := integration.SplitTool(tool)
	return ref == integration.ScriptRef
}

// scriptOf finds a declared function of the scope that the agent may call: the agent is in a pool,
// the scope declares it, a version a model wrote does not run scripts of the package.
func (g *Guard) scriptOf(ctx context.Context, s driver.ToolScope, tool string, events bool) (driver.ScriptFunction, error) {
	_, name := integration.SplitTool(tool)
	if !declared(s, tool) {
		if events {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "via": string(s.Via), "reason": integration.ReasonNotDeclared})
		}
		return driver.ScriptFunction{}, &DeniedError{Tool: tool, Reason: integration.ReasonNotDeclared}
	}
	i := slices.IndexFunc(s.Functions, func(f driver.ScriptFunction) bool { return f.Name == name })
	if i >= 0 {
		if why := g.generatedRefused(s.Functions[i]); why != "" {
			if events {
				g.event(ctx, s, EventDenied, map[string]any{"function": tool, "via": string(s.Via), "reason": why})
			}
			return driver.ScriptFunction{}, &DeniedError{Tool: tool, Reason: why}
		}
	}
	if i < 0 || g.cfg.Scripts == nil || !g.pooled(keyOf(ctx, s), s.Functions[i]) || s.Via == driver.ViaAction {
		return driver.ScriptFunction{}, &DeniedError{Tool: tool, Reason: ReasonNoPool}
	}
	f := s.Functions[i]
	if !g.endpointsOpen(keyOf(ctx, s), f) {
		return driver.ScriptFunction{}, &DeniedError{Tool: tool, Reason: ReasonEndpointUnknown}
	}
	return f, nil
}

// generatedRefused is why code a model wrote may not run: it is not a function of an integration
// (source_object, as in 014), or no pool of generated code takes it (generated_off); "" – it may, or
// people wrote it. Whether the owner's access is ok and agrees to the operations is checked by the call.
func (g *Guard) generatedRefused(f driver.ScriptFunction) string {
	switch {
	case !f.Generated():
		return ""
	case f.Integration == "":
		return ReasonSourceObject
	case g.snapshot().GeneratedPool() == nil:
		return ReasonGeneratedOff
	}
	return ""
}

// pooled says whether a pool takes calls of the function of the agent: a function of an integration goes
// only to the pool of generated code, an ordinary one to the pools of the agent.
func (g *Guard) pooled(agent access.AgentKey, f driver.ScriptFunction) bool {
	return len(g.snapshot().PoolsOfFunction(agent, f.Integration != "", f.Generated())) > 0
}

// endpointsOpen says whether every endpoint the function reads is in the registry and lets the agent in:
// a function that would be refused on its first request is not offered at all.
func (g *Guard) endpointsOpen(agent access.AgentKey, f driver.ScriptFunction) bool {
	snap := g.snapshot()
	for _, name := range f.Endpoints {
		e := snap.Endpoints[name]
		if e == nil || !e.Admits(agent) {
			return false
		}
	}
	return true
}

// RefsOffered says whether the model of the scope is offered a function script with a reference
// argument (spec 017): then the answers of the run are kept whole and carry their number. The same
// rule as scriptDefs, so the model sees numbers exactly when it can pass one on.
func (g *Guard) RefsOffered(ctx context.Context, s driver.ToolScope) bool {
	if s.Reads == nil || g.cfg.Scripts == nil || s.Via == driver.ViaAction {
		return false
	}
	for _, f := range s.Functions {
		if len(f.Refs) > 0 && declared(s, integration.ScriptRef+"."+f.Name) && g.offered(ctx, s, f) {
			return true
		}
	}
	return false
}

func (g *Guard) offered(ctx context.Context, s driver.ToolScope, f driver.ScriptFunction) bool {
	return g.generatedRefused(f) == "" && g.pooled(keyOf(ctx, s), f) && g.endpointsOpen(keyOf(ctx, s), f)
}

// refPattern is a reference to an answer of the run.
var refPattern = regexp.MustCompile(`^s([1-9][0-9]{0,8})$`)

// modelSchema is the input schema of a function as the model sees it: a reference argument says what
// it takes instead of x-charter-ref.
func modelSchema(f driver.ScriptFunction) json.RawMessage {
	if len(f.Refs) == 0 {
		return f.InputSchema
	}
	var m map[string]any
	if json.Unmarshal(f.InputSchema, &m) != nil {
		return f.InputSchema
	}
	props, _ := m["properties"].(map[string]any)
	for _, name := range f.Refs {
		p, _ := props[name].(map[string]any)
		if p == nil {
			continue
		}
		delete(p, "x-charter-ref")
		p["pattern"] = `^s[0-9]+$`
		d, _ := p["description"].(string)
		p["description"] = strings.TrimSpace(d + " A reference s<n> to an answer of a function read in this run (its \"ref\" or \"full:\"): the script gets that answer whole as a file.")
	}
	b, err := json.Marshal(m)
	if err != nil {
		return f.InputSchema
	}
	return b
}

// resolveRefs puts the answers the reference arguments name in place of the references: the script
// gets each as inputs/<argument>, the arguments say where and what. A reference the run does not have
// – of another run, made up, written wrong – gets one answer, so nothing of another run is told.
func (g *Guard) resolveRefs(ctx context.Context, s driver.ToolScope, f driver.ScriptFunction, args json.RawMessage) (json.RawMessage, []ScriptInput, error) {
	if len(f.Refs) == 0 {
		return args, nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return nil, nil, &driver.ToolError{Text: "the arguments are not a JSON object"}
	}
	var inputs []ScriptInput
	total := 0
	for _, name := range f.Refs {
		v, ok := m[name]
		if !ok {
			continue
		}
		ref, _ := v.(string)
		mm := refPattern.FindStringSubmatch(ref)
		if mm == nil || s.Reads == nil {
			return nil, nil, &driver.ToolError{Text: fmt.Sprintf("no such reference: %v", v)}
		}
		n, _ := strconv.Atoi(mm[1])
		k, text, err := s.Reads.Find(ctx, n)
		switch {
		case errors.Is(err, driver.ErrNoRef):
			return nil, nil, &driver.ToolError{Text: "no such reference: " + ref}
		case errors.Is(err, driver.ErrNotWhole):
			return nil, nil, &driver.ToolError{Text: ref + " was not kept whole: the script would count on part of it"}
		case err != nil:
			return nil, nil, fmt.Errorf("%w: %s", driver.ErrNotSent, g.mask(ctx, err.Error()))
		}
		total += len(text)
		if s.ReadsMax > 0 && total > s.ReadsMax {
			return nil, nil, &driver.ToolError{Text: fmt.Sprintf("the inputs are %d bytes, at most %d", total, s.ReadsMax)}
		}
		inputs = append(inputs, ScriptInput{Name: name, Ref: ref, SHA256: k.SHA256, Text: text})
		m[name] = map[string]any{"path": "inputs/" + name, "bytes": len(text), "sha256": hex.EncodeToString(k.SHA256)}
	}
	out, err := json.Marshal(m)
	return out, inputs, err
}

// scriptDefs are the functions script.* or script.<name> of the scope offers the model.
func (g *Guard) scriptDefs(ctx context.Context, s driver.ToolScope, decl string) []driver.ToolDef {
	if g.cfg.Scripts == nil || s.Via == driver.ViaAction {
		return nil
	}
	_, name := integration.SplitTool(decl)
	var out []driver.ToolDef
	for _, f := range s.Functions {
		if (name != "*" && f.Name != name) || !g.offered(ctx, s, f) {
			continue
		}
		out = append(out, g.def(ctx, integration.ScriptRef+"."+f.Name, driver.ToolDef{Name: f.Name, Description: f.Description,
			InputSchema: modelSchema(f), ReadOnlyHint: true}))
	}
	return out
}

// callScript checks the arguments of a script and runs it.
func (g *Guard) callScript(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	f, err := g.scriptOf(ctx, s, tool, true)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if n := g.cfg.Scripts.MaxArgs(); n > 0 && int64(len(args)) > n {
		return nil, &driver.ToolError{Text: fmt.Sprintf("the arguments are %d bytes, at most %d", len(args), n)}
	}
	if len(f.InputSchema) > 0 {
		if problems := schema.Check(f.InputSchema, args); len(problems) > 0 {
			return nil, &driver.ToolError{Text: "the arguments do not match the schema: " + strings.Join(problems, "; ")}
		}
	}
	given := args
	args, inputs, err := g.resolveRefs(ctx, s, f, args)
	if err != nil {
		var te *driver.ToolError
		if errors.As(err, &te) {
			g.event(ctx, s, EventScriptDenied, map[string]any{"function": tool, "reason": "ref", "text": te.Text})
		}
		return nil, err
	}
	out, err := g.cfg.Scripts.Call(ctx, s, f, args, inputs)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", driver.ErrNotSent, g.mask(ctx, err.Error()))
	}
	for _, ev := range out.Events {
		ev.Data["function"] = tool
		if ev.Kind == EventScriptCall && len(inputs) > 0 {
			var got []map[string]any
			for _, in := range inputs {
				got = append(got, map[string]any{"arg": in.Name, "ref": in.Ref, "bytes": len(in.Text), "sha256": hex.EncodeToString(in.SHA256)})
			}
			ev.Data["inputs"] = got
		}
		g.event(ctx, s, ev.Kind, ev.Data)
	}
	if out.Failure != "" {
		return nil, &driver.ToolError{Text: clip(g.mask(ctx, out.Text), maxErrorText)}
	}
	// the output of a script is not cut: it has no server whose limit would cut it
	return driver.Answer(ctx, s, g.readCall(ctx, tool, given), g.cfg.Masker.In(ctx).JSON(out.Output), 0), nil
}
