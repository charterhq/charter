package run_test

import (
	"encoding/json"
	"fmt"
	"strings"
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

// sc004Output is a tool result of about 6 KB, sc004Answer a model answer of about 800 bytes: the bodies
// S1t writes (a plain run of the plan keeps 20–100 KB of bodies).
var (
	sc004Output, _ = json.Marshal(map[string]any{"series": strings.Repeat(`{"t":1733040000,"v":"0.42"},`, 210)})
	sc004Answer    = strings.Repeat("The disk of db01 fills by 2 GB an hour; ", 20)
)

func sc004Events() []driver.StepEvent {
	n := 0
	var pending []driver.CallMessage
	call := func(id string) []driver.StepEvent {
		msgs := pending
		if n == 0 {
			msgs = []driver.CallMessage{{Role: "user", Source: driver.SourceInput, Text: `{"alertname":"DiskFull","instance":"db01"}`}}
		}
		n++
		pending = nil
		return []driver.StepEvent{{Kind: sc004CallStarted, ID: "call-" + id, Call: &driver.ModelCall{Messages: msgs}}, {Kind: sc004CallEnded, ID: "call-" + id,
			Call: &driver.ModelCall{Usage: driver.Usage{InputTokens: 1000, OutputTokens: 100, Cost: 0.001, Model: "m", Provider: "p"},
				Response: &driver.CallMessage{Role: "assistant", Source: driver.SourceModel, Text: sc004Answer}}}}
	}
	tool := func(id string) []driver.StepEvent {
		pending = append(pending, driver.CallMessage{Role: "tool", Source: driver.SourceTool, ToolCallID: "tool-" + id, Text: string(sc004Output)})
		in := json.RawMessage(fmt.Sprintf(`{"query":"node_filesystem_avail_bytes{instance=\"db01\"}","range":"1h","step":%s}`, id))
		return []driver.StepEvent{{Kind: driver.ToolCalled, ID: "tool-" + id, Tool: "metrics.query", Input: in},
			{Kind: driver.ToolAnswered, ID: "tool-" + id, Tool: "metrics.query", Output: sc004Output}}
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
