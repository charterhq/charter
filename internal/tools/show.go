package tools

import (
	"context"
	"encoding/json"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Shown are the names of the values of a change people would see as numbers, by argument, as the installation says how to
// read them (integration.Show). They are read with the key of the connection, and only by what the agent itself may read
// there. What was not found is left out: people see the number.
func (g *Guard) Shown(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) map[string]string {
	if isScript(tool) || g.NotConfigured() != nil {
		return nil
	}
	ref, fn := integration.SplitTool(tool)
	snap := g.snapshotOf(s)
	sys := snap.SystemOf(keyOf(ctx, s), ref)
	if sys == nil || !snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) || len(sys.Functions[fn].Show) == 0 {
		return nil
	}
	var given map[string]any
	if json.Unmarshal(args, &given) != nil {
		return nil
	}
	var out map[string]string
	for arg, how := range sys.Functions[fn].Show {
		call, ok := how.Call(given)
		if !ok || given[arg] == nil {
			continue
		}
		read := s
		read.Via, read.Declared, read.Live, read.BeforeSend, read.Reads = driver.ViaLoop, []string{ref + "." + how.Function}, nil, nil, nil
		// asked first, for a refusal of a call would stand in the journal of the run as one of the agent
		if _, _, reason, _ := g.systemProblem(ctx, snap, read, ref, how.Function); reason != "" {
			continue
		}
		answer, err := g.callSystem(ctx, read, ref+"."+how.Function, call)
		if err != nil {
			g.cfg.Log.Debug("the name of a value not read", "run_id", s.RunID, "function", tool, "argument", arg, "err", g.mask(ctx, err.Error()))
			continue
		}
		if name := how.Name(answer, given[arg]); name != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[arg] = name
		}
	}
	return out
}
