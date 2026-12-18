package run_test

import (
	"testing"

	"github.com/charterhq/charter/internal/run"
)

func TestModes(t *testing.T) {
	c := func(eff string, pending ...string) run.ConnectionState {
		return run.ConnectionState{Name: "c", Effective: eff, Pending: append([]string{}, pending...)}
	}
	for _, tc := range []struct {
		name string
		in   run.ConnectionState
		want string
	}{
		{"active", c(run.EffActive), run.ModeLive},
		{"shadow", c(run.EffShadow), run.ModeShadow},
		{"ungranted", c(run.EffUngranted), run.ModeShadow},
		{"paused", c(run.EffPaused), ""},
		// the builder's agent: its connection declares active, nothing is granted yet
		{"declared active without a grant", c(run.EffUngranted, "mode"), run.ModeAwaitingGrant},
		{"a version past the surface", c(run.EffActive, "actions"), run.ModeAwaitingGrant},
	} {
		if got := run.ConnectionMode(tc.in); got != tc.want {
			t.Errorf("connection %s: %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		in   []run.ConnectionState
		want string
	}{
		{"none", nil, ""},
		{"only paused", []run.ConnectionState{c(run.EffPaused)}, ""},
		{"all live", []run.ConnectionState{c(run.EffActive), c(run.EffActive)}, run.ModeLive},
		{"all shadow", []run.ConnectionState{c(run.EffShadow), c(run.EffUngranted)}, run.ModeShadow},
		{"live and shadow", []run.ConnectionState{c(run.EffActive), c(run.EffShadow)}, run.ModeMixed},
		{"live and paused", []run.ConnectionState{c(run.EffActive), c(run.EffPaused)}, run.ModeLive},
		{"one waits", []run.ConnectionState{c(run.EffActive), c(run.EffShadow, "reply")}, run.ModeAwaitingGrant},
	} {
		if got := run.AgentMode(tc.in); got != tc.want {
			t.Errorf("agent %s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
