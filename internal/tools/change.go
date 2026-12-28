package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Why a change of a system waits for a person.
const (
	NeedMode        = "mode"                     // the owner wants to see every one
	NeedNoTarget    = integration.ReasonNoTarget // the run has no event that says what it is about
	NeedOtherTarget = "other_target"             // the change is of something else than the event
)

// ActionNeed is what a change by a connection of the owner needs before it goes.
type ActionNeed struct {
	Change integration.Change
	// Person: someone with the right approves it first, for Reason.
	Person bool
	Reason string
}

// ActionNeed says how the action of a scope goes: nil when it does not go by a connection of the owner, else
// what is changed and whether a person looks first. A refusal is an error, as in Check.
func (g *Guard) ActionNeed(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (*ActionNeed, error) {
	if isScript(tool) || strings.HasPrefix(tool, "@") || g.NotConfigured() != nil {
		return nil, nil
	}
	ref, fn := integration.SplitTool(tool)
	snap := g.snapshotOf(s)
	if !snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		if len(s.Later) > 0 {
			return nil, &SystemError{Tool: tool, Reason: "arguments", Text: tool + " does not go by a connection of the owner: it takes no value of a step before it"}
		}
		return nil, nil
	}
	sys, c, err := g.decideSystem(ctx, snap, s, tool)
	if err != nil {
		return nil, err
	}
	a := c.Functions[fn]
	f, _ := sys.For(fn, &a)
	deny := func(reason, text string) error {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": reason})
		return &SystemError{Tool: tool, Reason: reason, Text: text}
	}
	defs, err := g.schemas(ctx, snap, c)
	if err != nil {
		return nil, fmt.Errorf("%w: the agreement cannot be read now", driver.ErrNotSent)
	}
	args, problems, refused, targetFrom := g.checkLater(ctx, snap, s, sys, fn, defs[fn].InputSchema, args)
	if refused != "" {
		return nil, deny("arguments", refused)
	}
	if len(problems) > 0 {
		return nil, deny("arguments", "the arguments are not those of "+tool+": "+strings.Join(problems, "; "))
	}
	if x := f.ClosedArg(args); x != "" {
		return nil, deny("arguments", "the argument "+x+" of "+tool+" is closed in this installation")
	}
	n := &ActionNeed{Change: integration.Change{Access: c.ID, System: ref, Function: fn, Title: sys.Title, FunctionTitle: f.Title, ActsAs: c.ActsAs,
		KeyRev: c.KeyRev, Address: c.Address, Digest: a.Digest, Mode: a.Mode, Target: f.TargetOf(args), TargetFrom: targetFrom, Recipient: f.RecipientOf(args),
		Unchecked: f.Expect == "" && f.Request == nil}}
	if f.Recipient != nil {
		switch {
		case n.Change.Recipient == "":
			return nil, deny(integration.ReasonRecipient, tool+" names nobody who gets the message")
		case a.Recipient != nil && a.Recipient.Value != n.Change.Recipient:
			return nil, deny(integration.ReasonRecipient, "the owner of the agent lets it write to "+a.Recipient.Title+" only")
		case a.Recipient != nil:
			n.Change.RecipientTitle = a.Recipient.Title
		}
	}
	switch {
	case a.Mode != integration.ModeAuto || !sys.AutoAllowedAs(fn, a.Digest):
		n.Change.Mode, n.Person, n.Reason = integration.ModeApproval, true, NeedMode
	case f.Recipient != nil:
		if a.Recipient == nil {
			n.Person, n.Reason = true, NeedMode
		}
	case s.Target == "" || s.TargetSource == "" || !slices.Contains(a.Origins, s.TargetSource):
		n.Person, n.Reason = true, NeedNoTarget
	case n.Change.Target != s.Target:
		n.Person, n.Reason = true, NeedOtherTarget
	default:
		n.Change.Origin = s.TargetSource
	}
	return n, nil
}

// changeSystem makes a change by the connection: at most one request, after BeforeSend has checked the rights of
// now and marked the call. Before it everything that fails is not sent; after it only an answer with what the
// installation expects is a success, and everything else may have been done.
func (g *Guard) changeSystem(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	later := func(what string) error { return fmt.Errorf("%w: %s, try later", driver.ErrNotSent, what) }
	if s.BeforeSend == nil {
		return nil, &SystemError{Tool: tool, Reason: integration.ReasonChanged, Text: tool + " changes the system and nobody checks it before it goes"}
	}
	if err := g.cfg.Live.Sync(ctx); err != nil {
		g.cfg.Log.Warn("integrations registry not confirmed before a change of a system", "run_id", s.RunID, "err", err)
		return nil, later("the connection cannot be checked now")
	}
	snap := g.snapshotOf(s)
	n, err := g.ActionNeed(ctx, s, tool, args)
	if err != nil {
		return nil, err
	}
	ref, fn := integration.SplitTool(tool)
	sys, c := snap.SystemOf(keyOf(ctx, s), ref), snap.SystemConnectionOf(keyOf(ctx, s), s.TrialObject, ref)
	if n == nil || sys == nil || c == nil || n.Change.Access != c.ID || n.Change.KeyRev != c.KeyRev {
		return nil, &SystemError{Tool: tool, Reason: integration.ReasonChanged, Text: "the connection to " + ref + " is not there any more"}
	}
	if full := g.spend(sys, c); full != "" {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": integration.ReasonRateLimited})
		return nil, &SystemError{Tool: tool, Reason: integration.ReasonRateLimited, Text: full}
	}
	cl, release, err := g.client(ctx, snap, sys, c)
	if err != nil {
		g.event(ctx, s, EventSecretMissing, map[string]any{"server": ref, "reason": "no key"})
		return nil, later("the key of " + sys.Title + " cannot be read now")
	}
	defer release()
	lctx, cancel := context.WithTimeout(ctx, sys.CallTimeout)
	err = g.compare(lctx, sys, c, cl, fn, true)
	cancel()
	if err != nil {
		var se *SystemError
		if errors.As(err, &se) {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": se.Reason})
			return nil, err
		}
		var u driver.Unauthorized
		if errors.As(err, &u) && u.Unauthorized() {
			_ = g.systemFailure(ctx, s, sys, c, tool, err, false) // the connection is marked
			return nil, &SystemError{Tool: tool, Reason: integration.ReasonKeyRefused, Text: sys.Title + " refuses the key: the owner of the agent gives a new one"}
		}
		if errors.Is(err, driver.ErrRefused) {
			// the key is good and has no right there: the same comes back however often the step repeats
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": "forbidden"})
			return nil, fmt.Errorf("%w: %s", driver.ErrRefused, clip(g.mask(ctx, err.Error()), maxErrorText))
		}
		g.event(ctx, s, EventServerUnavailable, map[string]any{"server": ref, "reason": g.mask(ctx, err.Error())})
		return nil, later(sys.Title + " does not answer now")
	}
	bound, err := json.Marshal(n.Change)
	if err != nil {
		return nil, err
	}
	if err := s.BeforeSend(ctx, bound); err != nil {
		return nil, err
	}
	// from here on the change is marked: a time of its own, what was spent before does not cut it
	cctx, done := context.WithTimeout(ctx, sys.CallTimeout)
	defer done()
	res, err := cl.b.Call(driver.AtMostOnce(cctx), "", fn, args)
	unknown := func(text string) error {
		text = clip(g.mask(ctx, text), maxErrorText)
		return fmt.Errorf("%w: %s", driver.ErrOutcomeUnknown, text)
	}
	var te *driver.ToolError
	switch {
	case errors.As(err, &te):
		return nil, unknown("the answer of " + sys.Title + ": " + te.Text)
	case errors.Is(err, driver.ErrRefused):
		if u := driver.Unauthorized(nil); errors.As(err, &u) && u.Unauthorized() {
			_ = g.systemFailure(ctx, s, sys, c, tool, err, false) // the connection is marked
		}
		return nil, fmt.Errorf("%w: %s", driver.ErrRefused, clip(g.mask(ctx, err.Error()), maxErrorText))
	case errors.Is(err, driver.ErrNotSent):
		return nil, fmt.Errorf("%w: no connection to %s", driver.ErrNotSent, sys.Title)
	case err != nil:
		if cctx.Err() != nil && ctx.Err() == nil {
			return nil, unknown(fmt.Sprintf("%s gave no answer within %s", sys.Title, sys.CallTimeout))
		}
		return nil, unknown(sys.Title + ": " + err.Error())
	}
	if expect := sys.Functions[fn].Expect; expect == "" && sys.Functions[fn].Request != nil {
		// the status said that it is done
	} else if expect == "" {
		if integration.Failed(res) {
			return nil, unknown("the answer of " + sys.Title + ": " + answerWords(res))
		}
	} else if _, ok := integration.Find(res, expect); !ok {
		return nil, unknown("the answer of " + sys.Title + ": " + answerWords(res))
	}
	return g.result(ctx, res, sys.MaxResultBytes), nil
}

// answerWords is an answer as people read it.
func answerWords(res json.RawMessage) string {
	var s string
	if json.Unmarshal(res, &s) == nil {
		return s
	}
	return string(res)
}

// LoopChanges are the functions of a scope a model may change a system by while it works: those the owner lets go without
// asking, for what the event of the run is about. A note says of any other why it is not offered. A trial has no event and
// makes nothing: it is offered all of them. The server is not asked.
func (g *Guard) LoopChanges(ctx context.Context, s driver.ToolScope, trial bool) (driver.ToolList, error) {
	var out driver.ToolList
	if nc := g.NotConfigured(); nc != nil {
		return out, nc
	}
	snap := g.snapshotOf(s)
	for _, tool := range s.Declared {
		ref, fn := integration.SplitTool(tool)
		note := func(why string) { out.Unavailable = append(out.Unavailable, driver.ToolNote{Tool: tool, Reason: why}) }
		if !snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
			note("it does not go with a key of the owner of the agent")
			continue
		}
		sys, c, reason, text := g.systemProblem(ctx, snap, s, ref, fn)
		if reason != "" {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": reason})
			note(text)
			continue
		}
		a := c.Functions[fn]
		f, _ := sys.For(fn, &a)
		switch {
		case trial:
		case a.Mode != integration.ModeAuto || !sys.AutoAllowedAs(fn, a.Digest), f.Recipient != nil && a.Recipient == nil:
			note("the owner of the agent wants to see every such change first: it is not made here")
			continue
		case f.Recipient == nil && (s.Target == "" || s.TargetSource == "" || !slices.Contains(a.Origins, s.TargetSource)):
			note("nothing says what this run may change without asking: it is not made here")
			continue
		}
		defs, err := g.schemas(ctx, snap, c)
		if err != nil {
			g.cfg.Log.Warn("functions of a connection not read", "system", ref, "err", err)
		}
		d, ok := defs[fn]
		if !ok {
			note(NoteServerUnavailable)
			continue
		}
		d.ReadOnlyHint = false
		d.InputSchema = f.OpenSchema(d.InputSchema)
		d = g.def(ctx, tool, d)
		d.ReadOnlyHint = false
		out.Defs = append(out.Defs, d)
	}
	return out, nil
}
