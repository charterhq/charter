// Package tools is the one implementation of the tools port in the core. Guard decides which functions
// a scope sees and checks every call, from the model loop and from actions alike.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/secret"
	"github.com/google/uuid"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// missing is what turns the tools port on.
var missing = []string{"an integrations file (agentctl integrations apply)"}

// maxErrorText bounds the text of an error of a tool the model and people get.
const maxErrorText = 2000

// Config of a Guard.
type Config struct {
	// Points are the action points of entitlements (spec 021): tools.call; nil allows everything.
	Points *entitlement.Points
	// Live is the registry of the replica; nil is an empty registry.
	Live *integration.Live
	// Store reads the keys of servers.
	Store *secret.Store
	// Masker masks what leaves the guard: results, errors, descriptions.
	Masker *secret.Set
	// Backends builds a client of a server.
	Backends BackendFactory
	// Systems builds a client of the server of a system with the headers of one connection.
	Systems SystemFactory
	// Connections reads and writes what the guard learns of a connection; nil – no systems here.
	Connections Connections
	// Budget counts the calls of a connection; nil – no bound.
	Budget Budget
	// Started keeps the calls with side effects of the model loop; nil keeps none (tests without a base).
	Started StartedStore
	Log     *slog.Logger
	Now     func() time.Time
	// Scripts runs package scripts; nil – no scripts here.
	Scripts Scripts
}

// Guard is driver.Tools over the registry of integrations.
type Guard struct {
	cfg   Config
	bk    backends
	lists listCache
	seen  seen
	sys   systemClients

	evMu   sync.Mutex
	events Events
}

type scopeInfo = driver.ToolScope

// New returns a guard.
func New(cfg Config) *Guard {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Guard{cfg: cfg, bk: backends{byNm: map[string]backendEntry{}}, lists: listCache{m: map[listKey]listEntry{}},
		seen: seen{runs: map[string]*attemptKeys{}}, sys: systemClients{byID: map[string]*systemClient{}}}
}

func (g *Guard) now() time.Time                            { return g.cfg.Now() }
func (g *Guard) snapshot() *integration.Snapshot           { return g.cfg.Live.Snapshot() }
func (g *Guard) mask(ctx context.Context, s string) string { return g.cfg.Masker.In(ctx).String(s) }

// NotConfigured says the port is off: the registry has no server.
func (g *Guard) NotConfigured() *driver.ErrNotConfigured {
	if g.snapshot().Empty() {
		return &driver.ErrNotConfigured{Port: "tools", Missing: missing}
	}
	return nil
}

// DeniedError is a call the policy refuses: final, never repeated.
type DeniedError struct {
	Tool, Reason string
}

func (e *DeniedError) Error() string {
	if e.Reason == integration.ReasonApproval {
		return "the access needs a human approval: " + e.Tool
	}
	if e.Reason == integration.ReasonShadow {
		return "the agent is in shadow, the call is not made: " + e.Tool
	}
	return e.Reason + ": " + e.Tool
}

// Is makes a refusal driver.ErrDenied.
func (e *DeniedError) Is(target error) bool { return target == driver.ErrDenied }

// path of a scope as the registry names it.
func path(s driver.ToolScope) string {
	switch {
	case s.Via == driver.ViaAction && s.Shadow:
		return integration.PathActionShadow
	case s.Via == driver.ViaAction:
		return integration.PathAction
	case s.Via == driver.ViaEval, s.Via == driver.ViaGather:
		return integration.PathEval
	case s.Shadow:
		return integration.PathShadow
	}
	return integration.PathLoop
}

// declared says whether the scope declares the tool, by name or as ref.*.
func declared(s driver.ToolScope, tool string) bool {
	ref, _ := integration.SplitTool(tool)
	for _, d := range s.Declared {
		if d == tool || d == ref+".*" {
			return true
		}
	}
	return false
}

// ReasonEntitlement is the reason of a refusal by the entitlement tools.call.
const ReasonEntitlement = "entitlement"

// entitled asks tools.call for a run: the first gate of a call, before functions, scripts and
// integrations part. A scope without an organization (an evaluation, a check before a run) is not a
// run and is not asked.
func (g *Guard) entitled(ctx context.Context, s driver.ToolScope, tool string, events bool) error {
	if !g.cfg.Points.Checks() || s.Org == uuid.Nil {
		return nil
	}
	err := g.cfg.Points.Allowed(ctx, entitlement.ToolsCall, entitlement.Subject{Org: s.Org, Account: s.Owner, Admin: s.OwnerAdmin, Agent: s.Agent})
	var d *entitlement.Denied
	if errors.As(err, &d) {
		if events {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "via": string(s.Via), "reason": ReasonEntitlement})
		}
		return &DeniedError{Tool: tool, Reason: ReasonEntitlement}
	}
	return err
}

// decision is a checked call: where it goes and whether it has side effects.
type decision struct {
	srv      *integration.Server
	ref, fn  string
	mutating bool
	grant    *integration.Access
}

// keyOf is the agent of a scope in its organization: of the run, else of the work of ctx (an
// evaluation, a check before a run).
func keyOf(ctx context.Context, s driver.ToolScope) access.AgentKey {
	if s.Org != uuid.Nil {
		return access.AgentKey{Org: s.Org, Name: s.Agent}
	}
	return access.AgentOf(ctx, s.Agent)
}

// decide applies the policy to a call of a tool in a scope; it writes the event of a refusal.
func (g *Guard) decide(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, tool string, calling bool) (decision, error) {
	ref, fn := integration.SplitTool(tool)
	if !declared(s, tool) {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "via": string(s.Via), "reason": integration.ReasonNotDeclared})
		return decision{}, &DeniedError{Tool: tool, Reason: integration.ReasonNotDeclared}
	}
	v := snap.Visible(keyOf(ctx, s), ref, fn, path(s))
	switch v.Reason {
	case "":
	case integration.ReasonNotConnected:
		g.event(ctx, s, EventNotConnected, map[string]any{"function": tool, "ref": ref})
		return decision{}, fmt.Errorf("%w: %s", driver.ErrNotConnected, tool)
	case integration.ReasonAccessInvalid:
		g.event(ctx, s, EventAccessInvalid, map[string]any{"function": tool, "granted_server": v.GrantedServer, "server": v.Server.Name})
		return decision{}, &DeniedError{Tool: tool, Reason: integration.ReasonNoAccess}
	default:
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": v.Server.Name, "via": string(s.Via), "reason": v.Reason})
		return decision{}, &DeniedError{Tool: tool, Reason: v.Reason}
	}
	d := decision{srv: v.Server, ref: ref, fn: fn, mutating: !v.Read, grant: v.Grant}
	// approval: required – only a draft a person approved; before the draft, a scenario that asks for one
	if s.Via == driver.ViaAction && d.grant != nil && d.grant.Approval == integration.ApprovalRequired {
		if !s.Approved && (calling || !s.ApprovalRequested) {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": v.Server.Name, "via": string(s.Via),
				"reason": integration.ReasonApproval})
			return decision{}, &DeniedError{Tool: tool, Reason: integration.ReasonApproval}
		}
	}
	return d, nil
}

// key reads the key of the agent for the server; a failure writes tool.secret_missing.
func (g *Guard) key(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, srv *integration.Server) error {
	_, err := snap.KeyOf(ctx, g.cfg.Store, srv, s.Agent)
	if err == nil {
		return nil
	}
	reason := "no key"
	if !errors.Is(err, secret.ErrNoValue) {
		reason = g.mask(ctx, err.Error())
	}
	if errors.Is(err, integration.ErrBoundElsewhere) {
		reason = "bound elsewhere"
	}
	g.event(ctx, s, EventSecretMissing, map[string]any{"server": srv.Name, "secret": srv.Auth.Secret, "reason": reason})
	return &KeyError{Server: srv.Name, Reason: reason}
}

// KeyError is a key of a server the guard could not read.
type KeyError struct{ Server, Reason string }

func (e *KeyError) Error() string { return "no key for " + e.Server + ": " + e.Reason }

// ActsInShadow says whether the access of an action lets it run while its connection is in shadow. It
// writes nothing: an action held back in shadow is the usual case, not a refusal.
func (g *Guard) ActsInShadow(ctx context.Context, s driver.ToolScope, tool string) bool {
	if isScript(tool) || !s.Shadow || s.Via != driver.ViaAction || g.NotConfigured() != nil {
		return false
	}
	ref, fn := integration.SplitTool(tool)
	if g.snapshotOf(s).BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		return false // a change of a connection waits for the live mode
	}
	v := g.snapshot().Visible(keyOf(ctx, s), ref, fn, path(s))
	return v.Reason == "" && v.Grant != nil && v.Grant.InShadow
}

// Check decides whether the tool may be called in the scope, without calling the server: the policy
// and the key. A key that cannot be read is not sent, not a refusal.
func (g *Guard) Check(ctx context.Context, s driver.ToolScope, tool string) error {
	if err := g.entitled(ctx, s, tool, true); err != nil {
		return err
	}
	if isScript(tool) {
		_, err := g.scriptOf(ctx, s, tool, false)
		return err
	}
	if nc := g.NotConfigured(); nc != nil {
		return nc
	}
	snap := g.snapshotOf(s)
	if ref, fn := integration.SplitTool(tool); snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		_, _, err := g.decideSystem(ctx, snap, s, tool)
		return err
	}
	d, err := g.decide(ctx, snap, s, tool, false)
	if err != nil {
		return err
	}
	if err := g.key(ctx, snap, s, d.srv); err != nil {
		return fmt.Errorf("%w: %w", driver.ErrNotSent, err)
	}
	return nil
}

// Call checks and calls a tool. See contracts/tools-port.md for the order.
func (g *Guard) Call(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	if err := g.entitled(ctx, s, tool, true); err != nil {
		return nil, err
	}
	if isScript(tool) {
		return g.callScript(ctx, s, tool, args)
	}
	if nc := g.NotConfigured(); nc != nil {
		return nil, nc
	}
	if ref, fn := integration.SplitTool(tool); g.snapshotOf(s).BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
		return g.callSystem(ctx, s, tool, args)
	} else if s.BeforeSend != nil {
		// decided as a change by the connection of the owner, and there is none any more: no other key takes its place
		return nil, &SystemError{Tool: tool, Reason: integration.ReasonChanged, Text: "the connection to " + ref + " is not there any more"}
	}
	if s.Via == driver.ViaAction {
		// an action runs on the registry of now: a revoked access must not slip through a stale snapshot
		if err := g.cfg.Live.Sync(ctx); err != nil {
			g.cfg.Log.Warn("integrations registry not confirmed before an action", "run_id", s.RunID, "err", err)
			return nil, fmt.Errorf("%w: registry not confirmed, try later", driver.ErrNotSent)
		}
	}
	snap := g.snapshotOf(s)
	d, err := g.decide(ctx, snap, s, tool, true)
	if err != nil {
		return nil, err
	}
	if d.mutating && !g.cfg.Live.Fresh() {
		g.cfg.Log.Warn("integrations registry not confirmed: a function with side effects waits", "run_id", s.RunID, "tool", tool)
		return nil, fmt.Errorf("%w: registry not confirmed, try later", driver.ErrNotSent)
	}
	if d.mutating && s.Via == driver.ViaLoop && s.Live != nil {
		live, err := s.Live(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: cannot check the mode of the connection now, try later", driver.ErrNotSent)
		}
		if !live {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": d.srv.Name, "via": string(s.Via), "reason": integration.ReasonShadow})
			return nil, &DeniedError{Tool: tool, Reason: integration.ReasonShadow}
		}
	}
	if err := g.key(ctx, snap, s, d.srv); err != nil {
		if s.Via == driver.ViaAction {
			return nil, fmt.Errorf("%w: %w", driver.ErrNotSent, err)
		}
		return nil, &driver.ToolError{Text: err.Error()}
	}
	b, err := g.backend(d.srv)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", driver.ErrNotSent, g.mask(ctx, err.Error()))
	}
	serverName := d.srv.ServerName(d.ref, d.fn)
	if d.mutating {
		if driver.HandingOver(ctx) {
			return nil, fmt.Errorf("%w: %w", driver.ErrNotSent, driver.ErrHandover)
		}
		// from its mark to its outcome a call with side effects is not cut by a core that stops
		var finished context.CancelFunc
		ctx, finished = driver.Finish(ctx, 0)
		defer finished()
	}
	var started int64
	guarded := d.mutating && s.Via == driver.ViaLoop && s.RunID != "" && g.cfg.Started != nil
	if guarded {
		c := StartedCall{RunID: s.RunID, State: s.State, StageSeq: s.StageSeq, Entry: s.Entry, Attempt: s.Attempt, Server: d.srv.Name, ServerFunction: serverName,
			Function: tool, ArgsFP: argsFP(args), Args: clip(g.mask(ctx, string(args)), maxErrorText)}
		done, err := g.cfg.Started.Earlier(ctx, c)
		if err != nil {
			g.cfg.Log.Warn("started calls not read", "run_id", s.RunID, "err", err)
			return nil, fmt.Errorf("%w: cannot check earlier calls now, try later", driver.ErrNotSent)
		}
		if done != nil {
			return g.keepDone(ctx, s, tool, args, alreadyDone(done.Result)), nil
		}
		if started, err = g.cfg.Started.Start(ctx, c); err != nil {
			g.cfg.Log.Warn("started call not written: the call is not made", "run_id", s.RunID, "tool", tool, "err", err)
			return nil, fmt.Errorf("%w: cannot record the call now, try later", driver.ErrNotSent)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, d.srv.CallTimeout)
	defer cancel()
	if d.mutating {
		cctx = driver.AtMostOnce(cctx)
	}
	res, err := b.Call(cctx, s.Agent, serverName, args)
	finish := func(outcome, result string) {
		if !guarded {
			return
		}
		// the change is made: that it was is worth the wait for a database that is away
		if err := outage.Patiently(context.WithoutCancel(ctx), outage.Patience, 2*time.Second, func(ctx context.Context) error {
			return g.cfg.Started.Finish(ctx, started, outcome, result)
		}); err != nil {
			g.cfg.Log.Warn("outcome of a started call not written: the next attempt fails the run", "run_id", s.RunID, "tool", tool, "err", err)
		}
	}
	timedOut := cctx.Err() != nil && ctx.Err() == nil
	var te *driver.ToolError
	switch {
	case err == nil:
		// a started call keeps what the model saw of it, without the number of a reference
		shown := g.result(ctx, res, d.srv.MaxResultBytes)
		finish(OutcomeDone, string(shown))
		if s.Reads == nil {
			return shown, nil
		}
		return driver.Answer(ctx, s, g.readCall(ctx, tool, args), g.cfg.Masker.In(ctx).JSON(res), d.srv.MaxResultBytes), nil
	case errors.As(err, &te):
		text := clip(g.mask(ctx, te.Text), maxErrorText)
		finish(OutcomeToolError, text)
		return nil, &driver.ToolError{Text: text}
	case errors.Is(err, driver.ErrNotSent):
		finish(OutcomeNotSent, "")
		g.event(ctx, s, EventServerUnavailable, map[string]any{"server": d.srv.Name, "reason": g.mask(ctx, err.Error())})
		var u driver.Unauthorized
		if errors.As(err, &u) && u.Unauthorized() {
			// the key may have been rotated in its backend: read it again, the next call carries the new one
			g.cfg.Store.Reread(ctx, snap.KeyRefs(d.srv, s.Agent)...)
			return nil, fmt.Errorf("%w: %w", driver.ErrNotSent, driver.ErrKeyRefused)
		}
		return nil, fmt.Errorf("%w: %s", driver.ErrNotSent, g.mask(ctx, err.Error()))
	}
	msg := g.mask(ctx, err.Error())
	if timedOut {
		g.event(ctx, s, EventTimeout, map[string]any{"function": tool, "server": d.srv.Name, "timeout_ms": d.srv.CallTimeout.Milliseconds()})
		msg = fmt.Sprintf("no answer within %s", d.srv.CallTimeout)
	}
	if d.mutating && s.Via != driver.ViaAction {
		// the function may have been done: nobody calls it again, people check by hand
		g.event(ctx, s, EventOutcomeUnknown, map[string]any{"function": tool, "server": d.srv.Name, "args_fp": argsFP(args)})
		return nil, fmt.Errorf("%w, check by hand: %s (%s)", driver.ErrOutcomeUnknown, tool, msg)
	}
	if !d.mutating && !timedOut {
		g.event(ctx, s, EventServerUnavailable, map[string]any{"server": d.srv.Name, "reason": msg})
	}
	if s.Via == driver.ViaAction {
		return nil, errors.New(msg) // the engine treats a lost answer of an action as an unknown outcome
	}
	return nil, &driver.ToolError{Text: msg}
}

// result masks the answer, then clips it: a secret on the edge is masked whole before the cut.
func (g *Guard) result(ctx context.Context, res json.RawMessage, limit int) json.RawMessage {
	masked := g.cfg.Masker.In(ctx).JSON(res)
	if len(masked) <= limit {
		return masked
	}
	b, _ := json.Marshal(clip(string(masked), limit))
	return b
}

// readCall names an answer for the run with the arguments masked.
func (g *Guard) readCall(ctx context.Context, tool string, args json.RawMessage) driver.ReadCall {
	return driver.ReadCall{Tool: tool, Args: g.cfg.Masker.In(ctx).JSON(args)}
}

// keepDone keeps the answer of a call done in an earlier attempt as the model gets it: only what that
// attempt saw is left of it, so a reference to it is refused.
func (g *Guard) keepDone(ctx context.Context, s driver.ToolScope, tool string, args, out json.RawMessage) json.RawMessage {
	if s.Reads == nil {
		return out
	}
	_, _ = s.Reads.Keep(ctx, g.readCall(ctx, tool, args), out, len(out), false)
	if !s.Refs {
		return out
	}
	b, _ := json.Marshal(map[string]any{"ref": driver.NotKept, "answer": out})
	return b
}

// alreadyDone is the answer of a call done in an earlier attempt: its saved result, not called again.
func alreadyDone(result string) json.RawMessage {
	r := json.RawMessage(result)
	if !json.Valid(r) {
		r, _ = json.Marshal(result)
	}
	b, _ := json.Marshal(map[string]any{"note": "already done in an earlier attempt, not called again", "result": r})
	return b
}

func clip(s string, n int) string { return driver.Clip(s, n, "") }

// modelName is the name a model driver gives a tool ("." becomes "__"); two tools with one such name
// clash.
func modelName(tool string) string { return strings.ReplaceAll(tool, ".", "__") }
