package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// SystemFactory builds a client of a system at an address for one connection: the headers hold its key and
// stay the same as long as the client lives.
type SystemFactory func(sys *integration.System, address string, headers map[string]string) (Backend, error)

// Connections is what the guard asks the store of connections.
type Connections interface {
	// Schemas are the functions agreed for a connection as the model sees them, by name.
	// object is the draft they are agreed for, "" – those in force.
	Schemas(ctx context.Context, id, object string) (map[string]driver.ToolDef, error)
	// OwnerOf is the owner of an agent; uuid.Nil when it is not published.
	OwnerOf(ctx context.Context, agent string) (uuid.UUID, error)
	// Seen keeps the digests the server shows now to the key of the revision, and Refused that it takes that key
	// no more.
	Seen(ctx context.Context, id string, keyRev int, digests map[string]string) error
	Refused(ctx context.Context, id string, keyRev int) error
	// Token is the token of a key that is a sign-in: see TokenFunc.
	Token(ctx context.Context, key string, refused int64) (Token, error)
	// Shown keeps what the server of a system shows, for the catalog.
	Shown(ctx context.Context, sys *integration.System, defs []driver.ToolDef) error
}

// Budget counts calls: in every limit or in none, then the number of the full one; -1 – counted.
type Budget interface {
	TakeAll(org uuid.UUID, limits ...budget.Limit) int
}

// keyTimes is how many times the rate of one agent the agents of one key have together: one of them alone does not
// take it all.
const keyTimes = 5

// spend counts a call of a connection; the text says which limit is full, "" – none.
func (g *Guard) spend(sys *integration.System, c *integration.SystemConnection) string {
	if g.cfg.Budget == nil {
		return ""
	}
	limits := []budget.Limit{{ID: c.ID, Times: 1}}
	if c.Key != "" {
		limits = append(limits, budget.Limit{ID: c.Key, Times: keyTimes})
	}
	switch g.cfg.Budget.TakeAll(c.Org, limits...) {
	case 0:
		return "too many calls of " + sys.Title + " in the last hour: try later"
	case 1:
		return "too many calls of " + sys.Title + " in the last hour by all the agents with this key: try later"
	}
	return ""
}

// idleClient is how long a client of a connection lives without a call: its session holds the key at the
// server of the system.
const idleClient = 5 * time.Minute

// snapshotOf is the registry as the scope sees it: with the systems the package of its version describes.
func (g *Guard) snapshotOf(s driver.ToolScope) *integration.Snapshot {
	own, _ := s.Systems.(integration.OwnSystems)
	return g.snapshot().With(own)
}

// systemProblem says why a function of a connection may not be called now; "" – it may. Its words go to the
// model: what is missing and who can help, never an address or a key.
func (g *Guard) systemProblem(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, ref, fn string) (*integration.System, *integration.SystemConnection, string, string) {
	k := keyOf(ctx, s)
	c, sys := snap.SystemConnectionOf(k, s.TrialObject, ref), snap.SystemOf(k, ref)
	if sys == nil {
		return nil, c, integration.ReasonForbidden, "the installation does not open the system " + ref + " to this agent"
	}
	reason := snap.SystemReason(k, s.TrialObject, ref, fn, path(s))
	switch reason {
	case integration.ReasonForbidden:
		_, why := sys.Allowed(fn)
		if why != "" {
			why = ": " + why
		}
		return sys, c, reason, ref + "." + fn + " is closed in this installation" + why
	case integration.ReasonStopped:
		why, _ := snap.Stopped(ref, k.Norm().Org)
		if why != "" {
			why = ": " + why
		}
		return sys, c, reason, sys.Title + " is stopped" + why
	case integration.ReasonClosedByAdmin:
		return sys, c, reason, "an administrator closed " + ref + "." + fn + " for the organization"
	case integration.ReasonNotConnectedSystem:
		return sys, nil, reason, "nobody connected " + sys.Title + " yet: the owner of the agent gives a key"
	case integration.ReasonRevoked:
		return sys, c, reason, "the connection to " + sys.Title + " was taken back: the owner of the agent connects it again"
	}
	owner, err := g.ownerOf(ctx, s)
	if err != nil {
		return sys, c, integration.ReasonOtherOwner, "the owner of the agent cannot be checked now, try later"
	}
	if owner != c.Owner {
		return sys, c, integration.ReasonOtherOwner, sys.Title + " was connected by another owner: the owner of the agent connects it again"
	}
	switch reason {
	case "":
		return sys, c, "", ""
	case integration.ReasonSwitchedOff:
		return sys, c, reason, "the owner of the agent has " + ref + "." + fn + " switched off for all their agents: they switch it on in the settings, Integrations"
	case integration.ReasonAddressClosed:
		return sys, c, reason, "the installation does not let agents work at the address of " + sys.Title + " any more: the owner of the agent connects it again"
	case integration.ReasonKeyRefused:
		return sys, c, reason, sys.Title + " refuses the key: the owner of the agent gives a new one"
	case integration.ReasonNeedsConsent:
		return sys, c, reason, "the owner of the agent has not agreed to " + ref + "." + fn + " yet"
	case integration.ReasonFunctionChanged:
		return sys, c, reason, ref + "." + fn + " is not what the owner of the agent agreed to any more: they look at it again"
	}
	if reason == integration.ReasonNotAChange {
		return sys, c, reason, ref + "." + fn + " only reads: it is no action"
	}
	// a change goes only as the action of a scenario, never in the middle of the thoughts of a model
	return sys, c, reason, ref + "." + fn + " changes the system: it is not called here"
}

func (g *Guard) ownerOf(ctx context.Context, s driver.ToolScope) (string, error) {
	switch {
	case s.TrialOwner != "":
		return s.TrialOwner, nil
	case s.Owner != uuid.Nil:
		return s.Owner.String(), nil
	case g.cfg.Connections == nil:
		return "", errors.New("no store of connections")
	}
	id, err := g.cfg.Connections.OwnerOf(ctx, s.Agent)
	if err != nil || id == uuid.Nil {
		return "", errors.Join(err, errors.New("the agent has no owner"))
	}
	return id.String(), nil
}

// decideSystem applies the policy to a function of a system; a refusal writes its event.
func (g *Guard) decideSystem(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, tool string) (*integration.System, *integration.SystemConnection, error) {
	if !declared(s, tool) {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "via": string(s.Via), "reason": integration.ReasonNotDeclared})
		return nil, nil, &DeniedError{Tool: tool, Reason: integration.ReasonNotDeclared}
	}
	ref, fn := integration.SplitTool(tool)
	sys, c, reason, text := g.systemProblem(ctx, snap, s, ref, fn)
	if reason == "" {
		return sys, c, nil
	}
	g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": reason})
	return sys, c, &SystemError{Tool: tool, Reason: reason, Text: text}
}

// SystemError is a function of a system the agent may not call now, and why.
type SystemError struct{ Tool, Reason, Text string }

func (e *SystemError) Error() string { return e.Text }

// Is makes it driver.ErrDenied: final for an action.
func (e *SystemError) Is(target error) bool { return target == driver.ErrDenied }

// listSystem is what the model gets of the declared functions of a system: those agreed, by the words and the
// arguments the owner agreed to, and a note for each it cannot use. The server is not asked.
func (g *Guard) listSystem(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, ref, fn string) ([]driver.ToolDef, []driver.ToolNote) {
	sys, c := snap.SystemOf(keyOf(ctx, s), ref), snap.SystemConnectionOf(keyOf(ctx, s), s.TrialObject, ref)
	fns := []string{fn}
	if fn == "*" {
		fns = nil
		if sys != nil && c != nil {
			for _, n := range sys.FunctionNames() {
				// "*" is what the file describes: a new function of the server comes to nobody by itself
				if _, ok := c.Functions[n]; ok && !sys.Functions[n].Listed && sys.Functions[n].Effect == integration.EffectRead {
					fns = append(fns, n)
				}
			}
		}
	}
	var schemas map[string]driver.ToolDef
	var defs []driver.ToolDef
	var notes []driver.ToolNote
	for _, f := range fns {
		tool := ref + "." + f
		_, _, reason, text := g.systemProblem(ctx, snap, s, ref, f)
		if reason != "" {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": reason})
			notes = append(notes, driver.ToolNote{Tool: tool, Reason: text})
			continue
		}
		if schemas == nil {
			var err error
			if schemas, err = g.schemas(ctx, snap, c); err != nil {
				g.cfg.Log.Warn("functions of a connection not read", "system", ref, "err", err)
				schemas = map[string]driver.ToolDef{}
			}
		}
		d, ok := schemas[f]
		if !ok {
			notes = append(notes, driver.ToolNote{Tool: tool, Reason: NoteServerUnavailable})
			continue
		}
		d.ReadOnlyHint = true
		d.InputSchema = sys.Functions[f].OpenSchema(d.InputSchema)
		defs = append(defs, g.def(ctx, tool, d))
	}
	return defs, notes
}

// callSystem calls a function of a system with the key of the connection. A refusal in a model loop is an
// answer the model goes on from.
func (g *Guard) callSystem(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (json.RawMessage, error) {
	if s.Via == driver.ViaAction {
		return g.changeSystem(ctx, s, tool, args)
	}
	soft := func(err error) error {
		var se *SystemError
		if errors.As(err, &se) {
			return &driver.ToolError{Text: se.Text}
		}
		return err
	}
	// a connection taken back stops at once, on every replica
	if err := g.cfg.Live.Sync(ctx); err != nil {
		g.cfg.Log.Warn("integrations registry not confirmed before a call of a system", "run_id", s.RunID, "err", err)
		return nil, &driver.ToolError{Text: "the connection cannot be checked now, try later"}
	}
	snap := g.snapshotOf(s)
	sys, c, err := g.decideSystem(ctx, snap, s, tool)
	if err != nil {
		return nil, soft(err)
	}
	ref, fn := integration.SplitTool(tool)
	if a := sys.Functions[fn].ClosedArg(args); a != "" {
		return nil, &driver.ToolError{Text: "the argument " + a + " of " + tool + " is closed in this installation"}
	}
	if full := g.spend(sys, c); full != "" {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": integration.ReasonRateLimited})
		return nil, soft(&SystemError{Tool: tool, Reason: integration.ReasonRateLimited, Text: full})
	}
	cl, release, err := g.client(ctx, snap, sys, c)
	if err != nil {
		g.event(ctx, s, EventSecretMissing, map[string]any{"server": ref, "reason": "no key"})
		return nil, &driver.ToolError{Text: "the key of " + sys.Title + " cannot be read now: the owner of the agent looks at the connection"}
	}
	defer release()
	cctx, cancel := context.WithTimeout(ctx, sys.CallTimeout)
	defer cancel()
	if err := g.compare(cctx, sys, c, cl, fn, false); err != nil {
		var se *SystemError
		if errors.As(err, &se) {
			g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": ref, "via": string(s.Via), "reason": se.Reason})
			return nil, soft(err)
		}
		return nil, g.systemFailure(ctx, s, sys, c, tool, err, cctx.Err() != nil && ctx.Err() == nil)
	}
	res, err := cl.b.Call(cctx, "", fn, args)
	if err != nil {
		return nil, g.systemFailure(ctx, s, sys, c, tool, err, cctx.Err() != nil && ctx.Err() == nil)
	}
	if s.Reads == nil {
		return g.result(ctx, res, sys.MaxResultBytes), nil
	}
	return driver.Answer(ctx, s, g.readCall(ctx, tool, args), g.cfg.Masker.In(ctx).JSON(res), sys.MaxResultBytes), nil
}

// systemFailure is a failed read as the model gets it; a key the server refuses marks the connection.
func (g *Guard) systemFailure(ctx context.Context, s driver.ToolScope, sys *integration.System, c *integration.SystemConnection, tool string, err error, timedOut bool) error {
	var te *driver.ToolError
	if errors.As(err, &te) {
		return &driver.ToolError{Text: clip(g.mask(ctx, te.Text), maxErrorText)}
	}
	var u driver.Unauthorized
	if errors.As(err, &u) && u.Unauthorized() {
		g.event(ctx, s, EventDenied, map[string]any{"function": tool, "server": sys.Name, "via": string(s.Via), "reason": integration.ReasonKeyRefused})
		if g.cfg.Connections != nil {
			if err := g.cfg.Connections.Refused(context.WithoutCancel(ctx), c.ID, c.KeyRev); err != nil {
				g.cfg.Log.Warn("a refused key not marked", "system", sys.Name, "err", err)
			}
		}
		return &driver.ToolError{Text: sys.Title + " refuses the key: the owner of the agent gives a new one"}
	}
	if errors.Is(err, driver.ErrRefused) {
		return &driver.ToolError{Text: clip(sys.Title+": "+g.mask(ctx, err.Error()), maxErrorText)}
	}
	if timedOut {
		g.event(ctx, s, EventTimeout, map[string]any{"function": tool, "server": sys.Name, "timeout_ms": sys.CallTimeout.Milliseconds()})
		return &driver.ToolError{Text: fmt.Sprintf("no answer within %s", sys.CallTimeout)}
	}
	g.event(ctx, s, EventServerUnavailable, map[string]any{"server": sys.Name, "reason": g.mask(ctx, err.Error())})
	return &driver.ToolError{Text: sys.Title + " does not answer now: " + g.mask(ctx, err.Error())}
}

// systemClient is the client of one revision of the key of a connection.
type systemClient struct {
	b    Backend
	rev  string
	key  int
	used time.Time
	busy int
	gone bool

	mu      sync.Mutex
	digests map[string]string
	listed  time.Time
}

type systemClients struct {
	mu   sync.Mutex
	byID map[string]*systemClient
	defs map[string]cachedDefs
}

type cachedDefs struct {
	gen  int64
	defs map[string]driver.ToolDef
}

func (g *Guard) schemas(ctx context.Context, snap *integration.Snapshot, c *integration.SystemConnection) (map[string]driver.ToolDef, error) {
	g.sys.mu.Lock()
	at := c.ID + "/" + c.For
	e, ok := g.sys.defs[at]
	g.sys.mu.Unlock()
	if ok && e.gen == snap.Generation {
		return e.defs, nil
	}
	if g.cfg.Connections == nil {
		return nil, errors.New("no store of connections")
	}
	defs, err := g.cfg.Connections.Schemas(ctx, c.ID, c.For)
	if err != nil {
		return nil, err
	}
	g.sys.mu.Lock()
	defer g.sys.mu.Unlock()
	if g.sys.defs == nil || len(g.sys.defs) > maxKeys {
		g.sys.defs = map[string]cachedDefs{}
	}
	g.sys.defs[at] = cachedDefs{gen: snap.Generation, defs: defs}
	return defs, nil
}

// client is the client of the connection as it is now. One of an old key, of a connection that is gone or idle
// is closed: the server keeps a key as long as a session lives. release lets it be closed.
func (g *Guard) client(ctx context.Context, snap *integration.Snapshot, sys *integration.System, c *integration.SystemConnection) (*systemClient, func(), error) {
	if g.cfg.Systems == nil {
		return nil, nil, errors.New("no client of systems")
	}
	spec := ""
	if sys.URL == "" {
		b, _ := json.Marshal([]any{sys.Functions, snap.Owners}) // the requests are the server here, and where owners may go its network
		spec = string(b)
	}
	rev := fmt.Sprintf("%d\x1f%s\x1f%s\x1f%v\x1f%s", c.KeyRev, c.Address, sys.URL, sys.Auth.Headers, spec)
	g.sweep(snap)
	g.sys.mu.Lock()
	cl := g.sys.byID[c.ID]
	if cl != nil && cl.rev == rev {
		cl.busy++
		cl.used = g.now()
		g.sys.mu.Unlock()
		return cl, func() { g.release(cl) }, nil
	}
	g.sys.mu.Unlock()
	values, err := snap.ConnectionValues(ctx, g.cfg.Store, sys, c)
	if err != nil {
		return nil, nil, err
	}
	b, err := Dial(g.cfg.Systems, sys, c.Address, values, func(key string) TokenFunc {
		return func(ctx context.Context, refused int64) (Token, error) {
			if g.cfg.Connections == nil {
				return Token{}, errors.New("no store of connections")
			}
			return g.cfg.Connections.Token(ctx, key, refused)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	cl = &systemClient{b: b, rev: rev, key: c.KeyRev, busy: 1, used: g.now()}
	g.sys.mu.Lock()
	old := g.sys.byID[c.ID]
	g.sys.byID[c.ID] = cl
	g.sys.mu.Unlock()
	if old != nil {
		g.retire(old)
	}
	return cl, func() { g.release(cl) }, nil
}

func (g *Guard) release(cl *systemClient) {
	g.sys.mu.Lock()
	cl.busy--
	closing := cl.gone && cl.busy == 0
	g.sys.mu.Unlock()
	if closing {
		_ = cl.b.Close()
	}
}

// retire closes a client nobody gets any more, after the calls it is in.
func (g *Guard) retire(cl *systemClient) {
	g.sys.mu.Lock()
	closing := !cl.gone && cl.busy == 0
	cl.gone = true
	g.sys.mu.Unlock()
	if closing {
		_ = cl.b.Close()
	}
}

// sweep closes the clients of connections that are gone, revoked or got another key, and the idle ones.
func (g *Guard) sweep(snap *integration.Snapshot) {
	alive := map[string]int{}
	for _, c := range snap.SystemConnections {
		if c.State != integration.ConnectionRevoked {
			alive[c.ID] = c.KeyRev
		}
	}
	var gone []*systemClient
	g.sys.mu.Lock()
	for id, cl := range g.sys.byID {
		rev, ok := alive[id]
		if !ok || cl.key != rev || cl.busy == 0 && g.now().Sub(cl.used) > idleClient {
			gone = append(gone, cl)
			delete(g.sys.byID, id)
		}
	}
	g.sys.mu.Unlock()
	for _, cl := range gone {
		g.retire(cl)
	}
}

// Sweep closes the clients nobody needs until ctx ends: a connection taken back ends its session at once.
func (g *Guard) Sweep(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.sweep(g.snapshot())
		}
	}
}

// compare looks whether the function on the server is still the one the owner agreed to, once in list_ttl; fresh
// asks the server now.
func (g *Guard) compare(ctx context.Context, sys *integration.System, c *integration.SystemConnection, cl *systemClient, fn string, fresh bool) error {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if fresh || cl.digests == nil || g.now().Sub(cl.listed) > sys.ListTTL {
		if fresh {
			ctx = driver.Fresh(ctx)
		}
		defs, err := cl.b.List(ctx, "")
		if err != nil {
			return err
		}
		cl.digests, cl.listed = Digests(sys, defs), g.now()
		if sys.AnyTool && g.cfg.Connections != nil {
			if err := g.cfg.Connections.Shown(context.WithoutCancel(ctx), sys, defs); err != nil {
				g.cfg.Log.Warn("what a server shows is not kept", "system", sys.Name, "err", err)
			}
		}
		seen := map[string]string{}
		for n := range c.Functions {
			seen[n] = cl.digests[n]
		}
		if g.cfg.Connections != nil && !sameDigests(seen, c.Seen) {
			if err := g.cfg.Connections.Seen(context.WithoutCancel(ctx), c.ID, c.KeyRev, seen); err != nil {
				g.cfg.Log.Warn("the functions a server shows not kept", "system", sys.Name, "err", err)
			}
		}
	}
	if cl.digests[fn] == c.Functions[fn].Digest {
		return nil
	}
	return &SystemError{Tool: sys.Name + "." + fn, Reason: integration.ReasonFunctionChanged,
		Text: sys.Name + "." + fn + " is not what the owner of the agent agreed to any more: they look at it again"}
}

// Digests are the digests of the functions of a system the server lists.
func Digests(sys *integration.System, defs []driver.ToolDef) map[string]string {
	out := map[string]string{}
	for _, d := range defs {
		if _, twice := out[d.Name]; !twice && sys.Takes(d.Name) {
			out[d.Name] = sys.DigestShown(d.Name, d.ReadOnlyHint, d.InputSchema)
		}
	}
	return out
}

// Shown are the functions of a server as the registry keeps them.
func Shown(defs []driver.ToolDef) []integration.ShownTool {
	out := make([]integration.ShownTool, 0, len(defs))
	for _, d := range defs {
		out = append(out, integration.ShownTool{Name: d.Name, Title: d.Title, Description: d.Description, ReadOnly: d.ReadOnlyHint, Schema: d.InputSchema})
	}
	return out
}

func sameDigests(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
