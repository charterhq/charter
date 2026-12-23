package tools

import (
	"context"
	"strings"
	"sync"
)

// Kinds of tool events in the journal.
const (
	EventDenied            = "tool.denied"
	EventServerUnavailable = "tool.server_unavailable"
	EventFunctionGone      = "tool.function_gone"
	EventAccessInvalid     = "tool.access_invalid"
	EventNotConnected      = "tool.not_connected"
	EventOutcomeUnknown    = "tool.outcome_unknown"
	EventTimeout           = "tool.timeout"
	EventSecretMissing     = "tool.secret_missing"
	// EventChangeSent is a change of a system that left the core, with what became of it.
	EventChangeSent = "tool.change_sent"
)

// Events writes tool events; the run engine implements it over its writer of journal_events.
type Events interface {
	ToolEvent(ctx context.Context, ev Event) error
}

// Event is one tool event: a refusal or a failure, never a success.
type Event struct {
	Kind     string
	RunID    string // empty without a run (eval, a check before a transition)
	StageSeq int64
	Agent    string
	Scenario string
	Data     map[string]any
}

// maxKeys bounds the events a guard remembers to skip repeats.
const maxKeys = 1000

// seen remembers the events of the current attempt of a stage of every run: a repeat of the same kind,
// function and server in one attempt writes no new row.
type seen struct {
	mu   sync.Mutex
	runs map[string]*attemptKeys
}

type attemptKeys struct {
	stage int64
	keys  map[string]bool
}

// first says whether the event is the first of its kind in the attempt; events without a run are always.
func (s *seen) first(ev Event, function, server string) bool {
	if ev.RunID == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.runs) > maxKeys {
		s.runs = map[string]*attemptKeys{}
	}
	a := s.runs[ev.RunID]
	if a == nil || a.stage != ev.StageSeq {
		a = &attemptKeys{stage: ev.StageSeq, keys: map[string]bool{}}
		s.runs[ev.RunID] = a
	}
	k := ev.Kind + "\x1f" + function + "\x1f" + server
	if a.keys[k] || len(a.keys) >= maxKeys {
		return false
	}
	a.keys[k] = true
	return true
}

// SetEvents gives the guard its writer of events; the engine is built after the guard.
func (g *Guard) SetEvents(ev Events) {
	g.evMu.Lock()
	g.events = ev
	g.evMu.Unlock()
}

// event writes a tool event of a scope, once per attempt of a stage; a failure goes to the log.
func (g *Guard) event(ctx context.Context, s scopeInfo, kind string, data map[string]any) {
	g.evMu.Lock()
	ev := g.events
	g.evMu.Unlock()
	if ev == nil {
		return
	}
	e := Event{Kind: kind, RunID: s.RunID, StageSeq: s.StageSeq, Agent: s.Agent, Scenario: s.Scenario, Data: data}
	fn, _ := data["function"].(string)
	srv, _ := data["server"].(string)
	if !strings.HasPrefix(kind, "tool.script_") && !g.seen.first(e, fn, srv) {
		return
	}
	if err := ev.ToolEvent(context.WithoutCancel(ctx), e); err != nil {
		g.cfg.Log.Warn("tool event not written", "kind", kind, "run_id", s.RunID, "err", err)
	}
}
