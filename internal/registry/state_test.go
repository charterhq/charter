package registry_test

import (
	"testing"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
)

func TestAgentState(t *testing.T) {
	act := func(open journal.Open, last string) *journal.AgentActivity {
		a := &journal.AgentActivity{Open: open}
		if last != "" {
			a.LastFinished = &journal.Finished{Status: last}
		}
		return a
	}
	off := func(conn, state string) registry.Switch { return registry.Switch{Connection: conn, State: state} }
	conns := []string{"c1", "c2"}
	for _, tc := range []struct {
		name     string
		switches []registry.Switch
		a        *journal.AgentActivity
		want     string
	}{
		{"nothing", nil, act(journal.Open{}, ""), registry.StateIdle},
		{"ok last", nil, act(journal.Open{}, "ok"), registry.StateIdle},
		{"running", nil, act(journal.Open{Running: 1}, "ok"), registry.StateWorking},
		{"waits", nil, act(journal.Open{Running: 1, Waiting: 1}, "ok"), registry.StateWaiting},
		{"failed, then runs", nil, act(journal.Open{Running: 1}, "failed"), registry.StateWorking},
		{"failed, then waits", nil, act(journal.Open{Running: 1, Waiting: 1}, "failed"), registry.StateWaiting},
		{"stuck and waits", nil, act(journal.Open{Running: 2, Stuck: 1, Waiting: 1}, "ok"), registry.StateBroken},
		{"invalid", nil, act(journal.Open{}, "invalid"), registry.StateBroken},
		{"over budget", nil, act(journal.Open{}, "budget_exceeded"), registry.StateBroken},
		{"stuck", nil, act(journal.Open{Running: 1, Stuck: 1}, "ok"), registry.StateBroken},
		// the activity names the last finished run that counts: a cancelled one after a failed one leaves it failed
		{"cancelled after failed", nil, act(journal.Open{}, "failed"), registry.StateBroken},
		{"agent off", []registry.Switch{off("", "off_owner")}, act(journal.Open{Running: 1}, "failed"), registry.StateStopped},
		{"agent on", []registry.Switch{off("", "on")}, act(journal.Open{}, ""), registry.StateIdle},
		{"one connection off", []registry.Switch{off("c1", "off_platform")}, act(journal.Open{}, ""), registry.StateIdle},
		{"every connection off", []registry.Switch{off("c1", "off_owner"), off("c2", "off_platform")}, act(journal.Open{}, ""), registry.StateStopped},
		{"agent paused", []registry.Switch{off("", "paused_owner")}, act(journal.Open{Running: 1, Waiting: 1}, "failed"), registry.StatePaused},
		{"one connection paused", []registry.Switch{off("c1", "paused_owner")}, act(journal.Open{}, ""), registry.StateIdle},
		{"every connection paused", []registry.Switch{off("c1", "paused_owner"), off("c2", "paused_platform")}, act(journal.Open{}, ""), registry.StatePaused},
		{"one paused, one off", []registry.Switch{off("c1", "paused_owner"), off("c2", "off_owner")}, act(journal.Open{}, ""), registry.StatePaused},
		{"agent paused, one off", []registry.Switch{off("", "paused_owner"), off("c1", "off_owner")}, act(journal.Open{}, ""), registry.StatePaused},
		{"agent paused, every connection off", []registry.Switch{off("", "paused_owner"), off("c1", "off_owner"), off("c2", "off_owner")}, act(journal.Open{}, ""), registry.StateStopped},
		{"agent off, connection paused", []registry.Switch{off("", "off_owner"), off("c1", "paused_owner")}, act(journal.Open{}, ""), registry.StateStopped},
		{"no journal", nil, nil, registry.StateUnknown},
		{"no journal, off", []registry.Switch{off("", "off_platform")}, nil, registry.StateStopped},
	} {
		if got := registry.AgentState(tc.switches, conns, tc.a); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// an agent without connections is not stopped by having none
	if got := registry.AgentState(nil, nil, act(journal.Open{}, "")); got != registry.StateIdle {
		t.Errorf("no connections: %q", got)
	}
}
