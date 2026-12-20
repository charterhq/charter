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

// Checks says whether the points ask anything: false for no points and for the open resolver
// without restrictions, so that the open build spends no query on a subject it would allow anyway.
func (p *Points) Checks() bool {
	if p == nil {
		return false
	}
	_, open := p.resolver.(OSS)
	return !open
}

// Allowed says whether the action of name may happen for s: nil, or *Denied. It checks the switch of
// the name; limits are checked by Do in the transaction of the action. The state of the organization
// is not checked here: begun runs live on in a paused organization (spec 021, plan Р13).
func (p *Points) Allowed(ctx context.Context, n Name, s Subject) error {
	if p == nil || n.d == nil {
		return nil
	}
	d := p.decide(ctx, n, s)
	if !d.Allowed {
		return &Denied{Entitlement: n.d.Name, Reason: "disabled", Source: "resolver"}
	}
	if n.d.Kind == Meter {
		for _, l := range d.Limits {
			if l.N <= 0 { // a meter limited to nothing is a meter switched off
				return &Denied{Entitlement: n.d.Name, Reason: "limit", Source: "resolver", Limit: l.N, Period: l.Period, Per: l.Per}
			}
		}
	}
	return nil
}

// Decide is the answer of the resolver for s, with the rules of failure applied.
func (p *Points) Decide(ctx context.Context, n Name, s Subject) Decision {
	if p == nil || n.d == nil {
		return Decision{Allowed: true}
	}
	return p.decide(ctx, n, s)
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
