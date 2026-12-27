package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/driver"
)

// BuiltinTrial is a built-in function a scenario declares among its tools: the model of an agent that
// writes packages tries the read functions of the integrations of the draft of the object on the access of
// its owner (spec 019). The model calls it as TrialTool.
const BuiltinTrial = "@trial"

// TrialTool is the name the model calls the trial by: the ref charter is the core's.
const TrialTool = "charter.trial"

// Builtins are the built-in functions a scenario may declare among its tools.
var Builtins = []string{BuiltinTrial, BuiltinFiles, BuiltinConnect, BuiltinLinks}

// Trials tries the read functions of the draft of an object (internal/trial): the answer is what the
// model may learn of the calls – outcomes, statuses, the shape of the answers without values.
type Trials interface {
	Trial(ctx context.Context, objectID string, args json.RawMessage) (json.RawMessage, error)
	// Samples calls the canaries with samples of the integrations of the files on the access of the owner for
	// the summary of a publication; a failed one refuses it (trial_failed).
	Samples(ctx context.Context, files []PublishFile, pub Publication) ([]PublishIntegration, error)
	// Ready says without a call what keeps Samples from being shown: no key, no agreement, nothing to call.
	Ready(ctx context.Context, files []PublishFile, pub Publication) error
	// System tries one system the draft of the object describes, for the person who has just agreed to it: outcomes and
	// names of fields, never values.
	System(ctx context.Context, objectID, system string) (json.RawMessage, error)
	// Canary runs the canaries of an integration of the published version of an agent and writes the
	// result (integration_canaries); the canary tick queues it.
	Canary(ctx context.Context, agent, integration string) error
}

// SetTrials gives the engine the trials of drafts; nil leaves @trial off.
func (e *Engine) SetTrials(t Trials) { e.trials = t }

// trialPort offers the model of a run over an object the trial of its draft beside the tools of the scope.
type trialPort struct {
	driver.ScopedTools
	trials Trials
	object string
	// scope keeps the answer of a trial with the other answers of the run, mask masks its arguments
	scope driver.ToolScope
	mask  func(json.RawMessage) json.RawMessage
}

// trialDef is the trial as the model sees it.
var trialDef = driver.ToolDef{Name: TrialTool, ReadOnlyHint: true,
	Description: "Try the read functions of the integrations of the draft package of this object on the access its owner " +
		"entered, and those of the systems it describes by requests: each canary is called once. The answer says for each call an outcome (ok, exit_code, " +
		"timeout, limit, denied_<reason>, http_4xx, http_5xx, invalid_json, ...), the HTTP statuses the system answered and " +
		"the shape of the answer as a JSON Schema without values; never the data. Of a system (kind: system) missing are the fields your description names and " +
		"the system does not give, system_shape is what it sent instead, untried – the canary of gave no value for the arguments. For an agent already published it says too how " +
		"the canaries of the published version go (published: ok, failing, broken, with the fields that changed). Save the draft " +
		"first: the trial reads the saved files. The same files and access give the same answer without calling the system again.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"integration":{"type":"string","description":"only this integration; all by default"}},"additionalProperties":false}`)}

func (p trialPort) List(ctx context.Context) (driver.ToolList, error) {
	l, err := p.ScopedTools.List(ctx)
	if err != nil {
		return l, err
	}
	l.Defs = append(l.Defs, trialDef)
	return l, nil
}

func (p trialPort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	if tool != TrialTool {
		return p.ScopedTools.Call(ctx, tool, args)
	}
	res, err := p.trials.Trial(ctx, p.object, args)
	if err != nil || p.scope.Reads == nil {
		return res, err
	}
	return driver.Answer(ctx, p.scope, driver.ReadCall{Tool: tool, Args: p.mask(args)}, res, 0), nil
}

// fixedTrial answers the trial of a case of an evaluation with the answer the case gives: an evaluation
// has no object and calls no system.
type fixedTrial json.RawMessage

func (f fixedTrial) Trial(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(f), nil
}

func (fixedTrial) Samples(context.Context, []PublishFile, Publication) ([]PublishIntegration, error) {
	return nil, nil
}

func (fixedTrial) Ready(context.Context, []PublishFile, Publication) error { return nil }

func (fixedTrial) System(context.Context, string, string) (json.RawMessage, error) {
	return nil, errors.New("an evaluation tries no system")
}

func (fixedTrial) Canary(context.Context, string, string) error { return nil }

// declaredTools are the tools of a scenario the guard decides on: built-in functions are the engine's.
func declaredTools(tools []string) []string {
	return slices.DeleteFunc(slices.Clone(tools), func(t string) bool { return strings.HasPrefix(t, "@") })
}
