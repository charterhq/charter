package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// TryRead reads by a function of a connected system for who writes the package of a draft: the way the core gathers
// before a model, on the connection of the draft and by the agreement of its owner. shown is what the function takes, as
// the owner agreed to it, also when the read fails; nil – unknown. A server of the installation is not read here: a draft
// has no access of its own there. A failure of the read is a *driver.GatherError.
func (g *Guard) TryRead(ctx context.Context, t SystemTry, function string, args json.RawMessage) (answer, shown json.RawMessage, err error) {
	s := driver.ToolScope{Agent: t.Agent, Scenario: "@trial", Version: "draft", Via: driver.ViaGather, Declared: []string{function}, Systems: t.Own,
		TrialOwner: t.Owner.String(), TrialObject: t.Object}
	if err := g.cfg.Live.Sync(ctx); err != nil {
		return nil, nil, fmt.Errorf("the connection cannot be checked now: %w", err)
	}
	snap := g.snapshotOf(s)
	ref, fn := integration.SplitTool(function)
	if !snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		return nil, nil, &driver.GatherError{Kind: driver.GatherDenied, Text: ref + " is no system this draft is connected to"}
	}
	if _, c, reason, _ := g.systemProblem(ctx, snap, s, ref, fn); reason == "" {
		if defs, err := g.schemas(ctx, snap, c); err == nil {
			shown = defs[fn].InputSchema
		}
	}
	answer, err = g.Gather(ctx, s, function, args)
	return answer, shown, err
}
