package entitlement

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

// DecideTimeout is how long an action waits for the resolver before it takes the last answer.
const DecideTimeout = 50 * time.Millisecond

// cacheSize is how many last answers the points keep for a resolver that fails.
const cacheSize = 4096

// Points are the action points of the core: one place that asks the resolver whether an action may
// happen and turns a no into *Denied. A nil *Points allows everything: a store or a test that has no
// points does what it did before entitlements.
type Points struct {
	resolver Resolver
	log      *slog.Logger
	subs     []Subscriber
	orgs     *Orgs
	st       states

	mu    sync.Mutex
	last  map[cacheKey]*list.Element
	order *list.List
}

type cacheKey struct {
	name    string
	org     uuid.UUID
	agent   string
	account uuid.UUID
	admin   bool
	token   string
}

type cached struct {
	key cacheKey
	d   Decision
}

// NewPoints are the points of an installation over its resolver.
func NewPoints(r Resolver, log *slog.Logger) *Points {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Points{resolver: r, log: log, last: map[cacheKey]*list.Element{}, order: list.New()}
}

// WithOrgs gives the points the organizations of the installation: what their admins restrict joins
// the answer of the resolver, the stricter wins.
func (p *Points) WithOrgs(o *Orgs) *Points {
	p.orgs = o
	return p
}

// Orgs are the organizations the points know; nil without them.
func (p *Points) Orgs() *Orgs {
	if p == nil {
		return nil
	}
	return p.orgs
}

// Checks says whether the points ask anything: false for no points and for the open resolver
// without overrides, so that the open build spends no query on a subject it would allow anyway.
func (p *Points) Checks() bool {
	if p == nil {
		return false
	}
	_, open := p.resolver.(OSS)
	return !open || p.orgs.Overridden()
}

// Bound is a limit and who set it: "resolver" or "admin".
type Bound struct {
	Limit
	Source string
}

// Answer is what may happen for a subject: refused, or allowed under the bounds that apply, in the
// order they are checked (org, agent, account; the resolver before the admin).
type Answer struct {
	Denied *Denied
	Bounds []Bound
}

// Allowed says whether the action of name may happen for s: nil, or *Denied. It checks the switches
// of the resolver and of the admin; limits are checked by Do in the transaction of the action. The
// state of the organization is not checked here: begun runs live on in a paused organization;
// Managed refuses the actions that manage agents.
func (p *Points) Allowed(ctx context.Context, n Name, s Subject) error {
	if d := p.Answer(ctx, n, s).Denied; d != nil {
		return d
	}
	return nil
}

// Answer joins the answer of the resolver, with the rules of failure applied, and the override of the
// admin of s.Org. The first refusal stands, in this order: the resolver turned the name off, the
// admin turned it off, the admin kept it for the platform role, then the limits by organization, agent
// and account (the resolver's before the admin's). The state of the organization comes before all of
// them where it applies (Managed, a new run).
func (p *Points) Answer(ctx context.Context, n Name, s Subject) Answer {
	if p == nil || n.d == nil {
		return Answer{}
	}
	d := p.decide(ctx, n, s)
	if !d.Allowed {
		return Answer{Denied: &Denied{Entitlement: n.d.Name, Reason: "disabled", Source: "resolver"}}
	}
	var ov *Override
	if org := p.orgs.Get(s.Org); org != nil {
		if o, ok := org.Overrides[n.d.Name]; ok {
			ov = &o
		}
	}
	if ov != nil && !ov.Enabled {
		return Answer{Denied: &Denied{Entitlement: n.d.Name, Reason: "disabled", Source: "admin"}}
	}
	if ov != nil && ov.AdminOnly && !s.Admin {
		return Answer{Denied: &Denied{Entitlement: n.d.Name, Reason: "admin_only", Source: "admin"}}
	}
	var bounds []Bound
	for _, per := range []Per{PerOrg, PerAgent, PerAccount} {
		for _, l := range d.Limits {
			if l.Per == per {
				bounds = append(bounds, Bound{l, "resolver"})
			}
		}
		if ov != nil {
			for _, l := range ov.Limits {
				if l.Per == per {
					bounds = append(bounds, Bound{l, "admin"})
				}
			}
		}
	}
	if n.d.Kind == Meter {
		for _, b := range bounds {
			// a meter limited to nothing is a meter switched off, whatever it would be counted by
			if b.N <= 0 && contains(n.d.Pers, b.Per) && contains(n.d.Periods, b.Period) {
				return Answer{Denied: b.denied(n, 0)}
			}
		}
	}
	return Answer{Bounds: p.applicable(n, s, bounds)}
}

func (b Bound) denied(n Name, used int64) *Denied {
	return &Denied{Entitlement: n.d.Name, Reason: "limit", Source: b.Source, Limit: b.N, Used: used, Period: b.Period, Per: b.Per}
}

// decide asks the resolver in its own goroutine, so that a resolver that does not listen to the
// context or panics holds nothing: after DecideTimeout, an error or a panic the last answer for the
// key stands, and without one the rule of the name.
func (p *Points) decide(ctx context.Context, n Name, s Subject) Decision {
	key := cacheKey{name: n.d.Name, org: s.Org, agent: s.Agent, account: s.Account, admin: s.Admin, token: s.Token}
	ctx, cancel := context.WithTimeout(ctx, DecideTimeout)
	defer cancel()
	type answer struct {
		d   Decision
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- answer{err: fmt.Errorf("the resolver panicked: %v", r)}
			}
		}()
		d, err := p.resolver.Decide(ctx, n.d.Name, s)
		ch <- answer{d, err}
	}()
	var a answer
	select {
	case a = <-ch:
	case <-ctx.Done():
		a.err = errors.New("the resolver did not answer in time")
	}
	if a.err == nil {
		p.remember(key, a.d)
		return a.d
	}
	if d, ok := p.recall(key); ok {
		p.log.Warn("entitlement resolver failed, the last answer stands", "entitlement", n.d.Name, "err", a.err)
		return d
	}
	p.log.Warn("entitlement resolver failed without a last answer", "entitlement", n.d.Name, "rule", n.d.OnFailure, "err", a.err)
	return Decision{Allowed: n.d.OnFailure == Allow}
}

func (p *Points) remember(k cacheKey, d Decision) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.last[k]; ok {
		e.Value.(*cached).d = d
		p.order.MoveToFront(e)
		return
	}
	p.last[k] = p.order.PushFront(&cached{key: k, d: d})
	if p.order.Len() > cacheSize {
		old := p.order.Back()
		p.order.Remove(old)
		delete(p.last, old.Value.(*cached).key)
	}
}

func (p *Points) recall(k cacheKey) (Decision, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.last[k]
	if !ok {
		return Decision{}, false
	}
	p.order.MoveToFront(e)
	return e.Value.(*cached).d, true
}
