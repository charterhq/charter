package run_test

import (
	"time"

	"github.com/charterhq/charter/internal/driver"
)

// The work of one run for SC-004: three model calls of 200 ms and five tool calls of 20 ms, as the
// events a model driver reports. Kinds are written as strings so the same file runs on the core
// before the journal, where the model call kinds do not exist yet.
const (
	sc004CallStarted driver.StepEventKind = "model-call-started"
	sc004CallEnded   driver.StepEventKind = "model-call-ended"
)

var sc004Pause = map[driver.StepEventKind]time.Duration{sc004CallEnded: 200 * time.Millisecond, driver.ToolAnswered: 20 * time.Millisecond}

func sc004Events() []driver.StepEvent {
	call := func(n string) []driver.StepEvent {
		return []driver.StepEvent{{Kind: sc004CallStarted, ID: "call-" + n}, {Kind: sc004CallEnded, ID: "call-" + n,
			Call: &driver.ModelCall{Usage: driver.Usage{InputTokens: 1000, OutputTokens: 100, Cost: 0.001, Model: "m", Provider: "p"}}}}
	}
	tool := func(n string) []driver.StepEvent {
		return []driver.StepEvent{{Kind: driver.ToolCalled, ID: "tool-" + n, Tool: "metrics.query"}, {Kind: driver.ToolAnswered, ID: "tool-" + n, Tool: "metrics.query"}}
	}
	var evs []driver.StepEvent
	evs = append(evs, call("1")...)
	evs = append(evs, tool("1")...)
	evs = append(evs, tool("2")...)
	evs = append(evs, tool("3")...)
	evs = append(evs, call("2")...)
	evs = append(evs, tool("4")...)
	evs = append(evs, tool("5")...)
	evs = append(evs, call("3")...)
	return evs
}
