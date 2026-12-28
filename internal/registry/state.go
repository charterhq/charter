package registry

import "github.com/charterhq/charter/internal/journal"

// Switch is a switch of an agent: the whole agent (Connection "") or one connection; State is on,
// paused_owner, paused_platform, off_owner or off_platform.
type Switch struct {
	Connection string `json:"connection"`
	State      string `json:"state"`
}

// States of an agent as the cube shows them (spec 012, FR-010).
const (
	StateStopped = "stopped"
	StatePaused  = "paused"
	StateBroken  = "broken"
	StateWaiting = "waiting"
	StateWorking = "working"
	StateIdle    = "idle"
	StateUnknown = "unknown"
)

// failed are the statuses of a finished run that break an agent; ok is the one that mends it.
var failed = map[string]bool{"failed": true, "invalid": true, "budget_exceeded": true}

// AgentState is the state of an agent by priority: stopped (the agent switched off whole, or every
// connection off) → paused (held at least paused whole, or every connection) → broken (a stuck run) → waiting (an open wait) → working (a run goes on)
// → broken (the last finished run that counts failed) → idle: what goes on now comes before what ended. connections are the names of its connections. Without
// the journal (a nil activity) only stopped is known, else unknown.
func AgentState(switches []Switch, connections []string, a *journal.AgentActivity) string {
	switch held(switches, connections) {
	case HoldOff:
		return StateStopped
	case HoldPaused:
		return StatePaused
	}
	if a == nil {
		return StateUnknown
	}
	switch {
	case a.Open.Stuck > 0:
		return StateBroken
	case a.Open.Waiting > 0:
		return StateWaiting
	case a.Open.Running > 0:
		return StateWorking
	case a.LastFinished != nil && failed[a.LastFinished.Status]:
		return StateBroken
	}
	return StateIdle
}

// held is the hold of the agent as a whole: the strongest of the agent's switch and a connection's for
// each connection, the weakest of those over its connections (one connection still on keeps it on).
// Without connections, the agent's switch alone.
func held(switches []Switch, connections []string) Hold {
	whole, conn := HoldOn, map[string]Hold{}
	for _, s := range switches {
		if s.Connection == "" {
			whole = HoldOf(s.State)
		} else {
			conn[s.Connection] = HoldOf(s.State)
		}
	}
	if len(connections) == 0 {
		return whole
	}
	least := HoldOff
	for _, c := range connections {
		least = min(least, max(whole, conn[c]))
	}
	return least
}
