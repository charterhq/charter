package tools

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Gather (driver.Gatherer) reads for a run before its model: the same policy, agreement, switches and masking as a read
// of the model, and only functions that read, in shadow and live alike. The answer comes whole, and a failure says
// whether asking again may help.
func (g *Guard) Gather(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	s.Via = driver.ViaGather
	denied := func(err error) error { return &driver.GatherError{Kind: driver.GatherDenied, Text: err.Error()} }
	if err := g.entitled(ctx, s, tool, true); errors.Is(err, driver.ErrDenied) {
		return nil, denied(err)
	} else if err != nil {
		return nil, &driver.GatherError{Kind: driver.GatherUnavailable, Text: "the entitlements cannot be checked now"}
	}
	if isScript(tool) {
		return nil, denied(errors.New("a script of the package is not read before the model"))
	}
	if nc := g.NotConfigured(); nc != nil {
		return nil, nc
	}
	if err := g.cfg.Live.Sync(ctx); err != nil {
		g.cfg.Log.Warn("integrations registry not confirmed before gathering", "run_id", s.RunID, "err", err)
		return nil, &driver.GatherError{Kind: driver.GatherUnavailable, Text: "the connection cannot be checked now"}
	}
	snap := g.snapshotOf(s)
	ref, fn := integration.SplitTool(tool)
	if snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		return g.gatherSystem(ctx, snap, s, tool, fn, args)
	}
	d, err := g.decide(ctx, snap, s, tool, true)
	if err != nil {
		return nil, denied(err)
	}
	if err := g.key(ctx, snap, s, d.srv); err != nil {
		return nil, denied(err)
	}
	b, err := g.backend(d.srv)
	if err != nil {
		return nil, &driver.GatherError{Kind: driver.GatherUnavailable, Text: g.mask(ctx, err.Error())}
	}
	cctx, cancel := context.WithTimeout(ctx, d.srv.CallTimeout)
	defer cancel()
	res, err := b.Call(cctx, s.Agent, d.srv.ServerName(d.ref, d.fn), args)
	if err == nil {
		return g.cfg.Masker.In(ctx).JSON(res), nil
	}
	timedOut := cctx.Err() != nil && ctx.Err() == nil
	kind := gatherKind(err, timedOut)
	var u driver.Unauthorized
	if errors.As(err, &u) && u.Unauthorized() {
		g.cfg.Store.Reread(ctx, snap.KeyRefs(d.srv, s.Agent)...) // rotated in its backend: the next run has the new one
	}
	if kind == driver.GatherUnavailable {
		event := EventServerUnavailable
		if timedOut {
			event = EventTimeout
		}
		g.event(ctx, s, event, map[string]any{"function": tool, "server": d.srv.Name, "reason": g.mask(ctx, err.Error())})
	}
	return nil, &driver.GatherError{Kind: kind, Text: g.failed(ctx, ref, d.srv.CallTimeout.String(), err, kind, timedOut)}
}

func (g *Guard) gatherSystem(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, tool, fn string, args json.RawMessage) (json.RawMessage, error) {
	sys, c, err := g.decideSystem(ctx, snap, s, tool)
	if err != nil {
		return nil, &driver.GatherError{Kind: driver.GatherDenied, Text: err.Error()}
	}
	if a := sys.Functions[fn].ClosedArg(args); a != "" {
		return nil, &driver.GatherError{Kind: driver.GatherDenied, Text: "the argument " + a + " of " + tool + " is closed in this installation"}
	}
	if full := g.spend(sys, c); full != "" {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": sys.Name, "via": string(s.Via), "reason": integration.ReasonRateLimited})
		return nil, &driver.GatherError{Kind: driver.GatherSpent, Text: full}
	}
	cl, release, err := g.client(ctx, snap, sys, c)
	if err != nil {
		g.event(ctx, s, EventSecretMissing, map[string]any{"server": sys.Name, "reason": "no key"})
		return nil, &driver.GatherError{Kind: driver.GatherDenied, Text: "the key of " + sys.Title + " cannot be read now: the owner of the agent looks at the connection"}
	}
	defer release()
	cctx, cancel := context.WithTimeout(ctx, sys.CallTimeout)
	defer cancel()
	if err = g.compare(cctx, sys, c, cl, fn, false); err == nil {
		var res json.RawMessage
		if res, err = cl.b.Call(cctx, "", fn, args); err == nil {
			return g.cfg.Masker.In(ctx).JSON(res), nil
		}
	}
	var se *SystemError
	if errors.As(err, &se) {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": sys.Name, "via": string(s.Via), "reason": se.Reason})
		return nil, &driver.GatherError{Kind: driver.GatherDenied, Text: err.Error()}
	}
	timedOut := cctx.Err() != nil && ctx.Err() == nil
	kind := gatherKind(err, timedOut)
	_ = g.systemFailure(ctx, s, sys, c, tool, err, timedOut) // its events, and a refused key is marked
	return nil, &driver.GatherError{Kind: kind, Text: g.failed(ctx, sys.Title, sys.CallTimeout.String(), err, kind, timedOut)}
}

// gatherKind says whether asking again may help.
func gatherKind(err error, timedOut bool) string {
	var u driver.Unauthorized
	var ce *connector.Error
	var te *driver.ToolError
	var big interface{ TooBig() bool }
	switch {
	case timedOut:
		return driver.GatherUnavailable
	case errors.As(err, &u) && u.Unauthorized():
		return driver.GatherDenied
	case errors.As(err, &ce):
		switch {
		case ce.Kind == connector.KindTimeout, ce.Kind == connector.KindUnreachable, ce.Status == 408, ce.Status == 425, ce.Status == 429, ce.Status >= 500:
			return driver.GatherUnavailable
		case ce.Status == 403, ce.Kind == connector.KindAddress:
			return driver.GatherDenied
		}
		return driver.GatherBadAnswer
	case errors.As(err, &te), errors.As(err, &big) && big.TooBig():
		return driver.GatherBadAnswer
	case errors.Is(err, driver.ErrRefused):
		return driver.GatherDenied
	}
	return driver.GatherUnavailable
}

// failed is a failure in words for people: whose, and what the owner of the agent can do.
func (g *Guard) failed(ctx context.Context, title, limit string, err error, kind string, timedOut bool) string {
	var u driver.Unauthorized
	switch {
	case timedOut:
		return title + " gave no answer within " + limit
	case errors.As(err, &u) && u.Unauthorized():
		return title + " refuses the key: the owner of the agent gives a new one"
	}
	// these two speak without an address; what a client of a server says names it, and stays in the journal
	var ce *connector.Error
	var te *driver.ToolError
	why := ""
	if errors.As(err, &ce) || errors.As(err, &te) {
		why = ": " + clip(g.mask(ctx, err.Error()), maxErrorText)
	}
	switch kind {
	case driver.GatherUnavailable:
		return title + " does not answer now" + why
	case driver.GatherDenied:
		return title + " does not let the agent read this" + why
	}
	return title + " answered with an error" + why
}
