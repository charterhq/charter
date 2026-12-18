package registry

import "github.com/charterhq/charter/internal/journal"

// Switch is a switch of an agent: the whole agent (Connection "") or one connection; State is on,
// off_owner or off_platform.
type Switch struct {
	Connection string `json:"connection"`
	State      string `json:"state"`
}

// States of an agent as the cube shows them (spec 012, FR-010).
const (
	StateStopped = "stopped"
	StateBroken  = "broken"
	StateWaiting = "waiting"
	StateWorking = "working"
	StateIdle    = "idle"
	StateUnknown = "unknown"
)

// failed are the statuses of a finished run that break an agent; ok is the one that mends it.
var failed = map[string]bool{"failed": true, "invalid": true, "budget_exceeded": true}

// AgentState is the state of an agent by priority: stopped (the agent switched off whole, or every
// connection off) → broken (a stuck run, or the last finished run that counts failed) → waiting (an
// open wait) → working (a run goes on) → idle. connections are the names of its connections. Without
// the journal (a nil activity) only stopped is known, else unknown.
func AgentState(switches []Switch, connections []string, a *journal.AgentActivity) string {
	if stopped(switches, connections) {
		return StateStopped
	}
	if a == nil {
		return StateUnknown
	}
	switch {
	case a.Open.Stuck > 0 || a.LastFinished != nil && failed[a.LastFinished.Status]:
		return StateBroken
	case a.Open.Waiting > 0:
		return StateWaiting
	case a.Open.Running > 0:
		return StateWorking
	}
	return StateIdle
}

func stopped(switches []Switch, connections []string) bool {
	off := map[string]bool{}
	for _, s := range switches {
		if s.State == "on" {
			continue
		}
		if s.Connection == "" {
			return true
		}
		off[s.Connection] = true
	}
	if len(connections) == 0 {
		return false
	}
	for _, c := range connections {
		if !off[c] {
			return false
		}
	}
	return true
}
