package integration

import (
	"slices"
	"sort"
	"strings"

	"github.com/charterhq/charter/internal/access"
)

// Paths of a call, as the core names them (driver.CallPath).
const (
	PathLoop   = "loop"
	PathAction = "action"
	PathEval   = "eval"
	// PathShadow is the loop of a run in shadow: what it would change is refused.
	PathShadow = "shadow"
	// PathActionShadow is the action of a run in shadow: refused without in_shadow of the access.
	PathActionShadow = "action-shadow"
)

// Reasons a function is not visible.
const (
	ReasonNoAccess    = "no access"
	ReasonNotDeclared = "not declared"
	// ReasonShadow: the access is there, the run is in shadow and changes nothing.
	ReasonShadow        = "shadow"
	ReasonNotInAgents   = "not in agents"
	ReasonApproval      = "approval required"
	ReasonNameClash     = "name clash"
	ReasonNotConnected  = "not connected"
	ReasonAccessInvalid = "access invalid"

	// Reasons of a system an owner connects the agent to.
	ReasonNotConnectedSystem = "not_connected_system"
	ReasonRevoked            = "revoked"
	ReasonKeyRefused         = "key_refused"
	ReasonNeedsConsent       = "needs_consent"
	ReasonFunctionChanged    = "function_changed"
	ReasonForbidden          = "function_forbidden"
	ReasonLoopChange         = "loop_change"
	ReasonOtherOwner         = "other_owner"
	ReasonRateLimited        = "rate_limited"
	ReasonStopped            = "stopped"
	ReasonNoTarget           = "no_target"
	ReasonAddressClosed      = "address_closed"
	// ReasonNotAChange: a function that only reads is no action.
	ReasonNotAChange = "not_a_change"
	// ReasonRecipient: a message to someone else than the owner of the agent named.
	ReasonRecipient = "recipient"
	// ReasonChanged: what people approved is not what would go now.
	ReasonChanged = "changed_since_approval"
	// ReasonNoPool: a package script of an agent no pool of runners takes calls of.
	ReasonNoPool = "no pool"
)

// Visibility is the decision on one function of a ref for an agent on a path.
type Visibility struct {
	Server *Server
	// Read says the function is in read of its ref: no access needed.
	Read bool
	// Grant is the access that lets the function in, if it is not read.
	Grant *Access
	// Reason says why the function is not visible; empty when it is.
	Reason string
	// GrantedServer is the server of an access that leads elsewhere now (access invalid).
	GrantedServer string
}

// Visible decides whether an agent sees a function of a ref on a path. The function is declared:
// declaring is the scope's business. On the action path an access with approval: required is visible
// here; whether the draft is approved is decided at the call.
func (s *Snapshot) Visible(agent access.AgentKey, ref, function, path string) Visibility {
	srv, ok := s.Resolve(ref)
	if !ok {
		return Visibility{Reason: ReasonNotConnected}
	}
	v := Visibility{Server: srv}
	if !srv.Admits(agent) {
		v.Reason = ReasonNotInAgents
		return v
	}
	if srv.IsRead(ref, function) {
		v.Read = true
		return v
	}
	g, ok := s.Grant(agent, ref, function)
	if !ok {
		// an access given through another server for the same ref is no access here
		for _, a := range s.Access {
			if agent.Default() && a.Agent == agent.Name && a.Ref == ref && a.Function == function {
				v.Reason, v.GrantedServer = ReasonAccessInvalid, a.Server
				return v
			}
		}
		v.Reason = ReasonNoAccess
		return v
	}
	if g.Server != srv.Name {
		v.Reason, v.GrantedServer = ReasonAccessInvalid, g.Server
		return v
	}
	switch path {
	case PathEval:
		v.Reason = ReasonNoAccess // an evaluation reads only
	case PathLoop, PathShadow:
		if g.Via != ViaLoop {
			v.Reason = ReasonNoAccess
		} else if path == PathShadow {
			v.Reason = ReasonShadow
		}
	case PathActionShadow:
		if !g.InShadow {
			v.Reason = ReasonShadow
		}
	}
	if v.Reason == "" {
		v.Grant = &g
	}
	return v
}

// RefOf parses the name of a function on a prefixed server into its ref and function, by the longest
// ref of the naming set the server serves. ok is false when no ref fits.
func (s *Snapshot) RefOf(srv *Server, name string) (ref, function string, ok bool) {
	if !srv.Prefixed() {
		if len(srv.Refs) == 1 {
			return srv.Refs[0], name, true
		}
		return "", "", false
	}
	candidates := slices.Clone(srv.Refs)
	if srv.Gateway {
		for _, r := range s.Refs {
			if got, ok := s.Resolve(r); ok && got == srv {
				candidates = append(candidates, r)
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return len(candidates[i]) > len(candidates[j]) })
	for _, r := range candidates {
		if rest, ok := strings.CutPrefix(name, r+srv.Separator); ok && rest != "" {
			return r, rest, true
		}
	}
	return "", "", false
}
