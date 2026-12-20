package integration_test

import (
	"slices"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
)

// A function of an integration goes only to the pool of generated code, which takes any agent; an
// ordinary function never goes there; without that pool a function of an integration goes to the pools
// of the agent.
func TestPoolsOfFunction(t *testing.T) {
	snap := &integration.Snapshot{
		Pools: map[string]*integration.Pool{
			"qa":        {Name: "qa", Agents: []string{"tracer"}},
			"generated": {Name: "generated", Agents: []string{"tracer"}, Generated: true},
		},
		Owners: integration.Owners{Enabled: true, GeneratedPool: "generated"},
	}
	for _, c := range []struct {
		agent string
		integ bool
		want  []string
	}{
		{"tracer", false, []string{"qa"}},
		{"tracer", true, []string{"generated"}},
		{"stranger", true, []string{"generated"}},
		{"stranger", false, nil},
	} {
		if got := snap.PoolsOfFunction(access.DefaultAgent(c.agent), c.integ, false); !slices.Equal(got, c.want) {
			t.Errorf("%s, integration %v: %v, want %v", c.agent, c.integ, got, c.want)
		}
	}
	// code a model wrote: only a function of an integration, only in the pool of generated code
	if got := snap.PoolsOfFunction(access.DefaultAgent("tracer"), true, true); !slices.Equal(got, []string{"generated"}) {
		t.Errorf("generated function of an integration: %v", got)
	}
	if got := snap.PoolsOfFunction(access.DefaultAgent("tracer"), false, true); got != nil {
		t.Errorf("generated ordinary function: %v", got)
	}
	if got := snap.PoolsOf(access.DefaultAgent("tracer")); !slices.Equal(got, []string{"qa"}) {
		t.Errorf("pools of ordinary functions: %v", got)
	}

	snap.Owners.GeneratedPool, snap.Pools["generated"].Generated = "", false
	if got := snap.PoolsOfFunction(access.DefaultAgent("tracer"), true, false); !slices.Equal(got, []string{"generated", "qa"}) {
		t.Errorf("without a pool of generated code: %v", got)
	}
	if got := snap.PoolsOfFunction(access.DefaultAgent("tracer"), true, true); got != nil {
		t.Errorf("generated code without a pool of generated code: %v", got)
	}
}
