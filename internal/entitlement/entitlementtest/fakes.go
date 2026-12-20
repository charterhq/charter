// Package entitlementtest has the doubles of a resolver and a subscriber for the tests of the core.
package entitlementtest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
)

// Resolver answers what the test sets: a decision per name (allowed without one), an error, a panic or
// a delay; and a state per organization.
type Resolver struct {
	mu        sync.Mutex
	decisions map[string]entitlement.Decision
	states    map[uuid.UUID]entitlement.State
	err       error
	panic     bool
	delay     time.Duration
	calls     int
}

// NewResolver allows everything until the test says otherwise.
func NewResolver() *Resolver {
	return &Resolver{decisions: map[string]entitlement.Decision{}, states: map[uuid.UUID]entitlement.State{}}
}

// Set answers d for name.
func (r *Resolver) Set(name string, d entitlement.Decision) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decisions[name] = d
}

// Disable answers no for name.
func (r *Resolver) Disable(name string) { r.Set(name, entitlement.Decision{}) }

// Limit allows name up to the limits.
func (r *Resolver) Limit(name string, limits ...entitlement.Limit) {
	r.Set(name, entitlement.Decision{Allowed: true, Limits: limits})
}

// Reset allows everything again.
func (r *Resolver) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decisions = map[string]entitlement.Decision{}
	r.err, r.panic, r.delay = nil, false, 0
}

// SetState answers s for org.
func (r *Resolver) SetState(org uuid.UUID, s entitlement.State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states[org] = s
}

// Fail makes every answer an error (nil heals).
func (r *Resolver) Fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

// Panic makes every answer panic.
func (r *Resolver) Panic(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.panic = on
}

// Delay makes every answer wait d, ignoring the context: a resolver that does not listen.
func (r *Resolver) Delay(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delay = d
}

// Calls is how many times Decide was called.
func (r *Resolver) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *Resolver) Decide(_ context.Context, name string, _ entitlement.Subject) (entitlement.Decision, error) {
	r.mu.Lock()
	r.calls++
	d, ok := r.decisions[name]
	err, p, delay := r.err, r.panic, r.delay
	r.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if p {
		panic("entitlementtest: the resolver panics")
	}
	if err != nil {
		return entitlement.Decision{}, err
	}
	if !ok {
		return entitlement.Decision{Allowed: true}, nil
	}
	return d, nil
}

func (r *Resolver) OrgState(_ context.Context, org uuid.UUID) (entitlement.State, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return "", r.err
	}
	if s, ok := r.states[org]; ok {
		return s, nil
	}
	return entitlement.Active, nil
}

// ErrDown is the error of a resolver that is down.
var ErrDown = errors.New("entitlementtest: the resolver is down")

// Subscriber keeps what it got; it can fail the next n deliveries or take its time.
type Subscriber struct {
	mu    sync.Mutex
	name  string
	got   []entitlement.Event
	seen  map[string]bool
	failN int
	delay time.Duration
	tries int
}

// NewSubscriber is a subscriber of this name.
func NewSubscriber(name string) *Subscriber { return &Subscriber{name: name, seen: map[string]bool{}} }

func (s *Subscriber) Name() string { return s.name }

// FailNext fails the next n deliveries.
func (s *Subscriber) FailNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failN = n
}

// Delay makes every delivery take d.
func (s *Subscriber) Delay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

func (s *Subscriber) Deliver(_ context.Context, events []entitlement.Event) error {
	s.mu.Lock()
	delay := s.delay
	s.tries++
	if s.failN > 0 {
		s.failN--
		s.mu.Unlock()
		return errors.New("entitlementtest: the subscriber fails")
	}
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range events {
		if !s.seen[e.Key] { // drops repeats by key, as a subscriber must
			s.seen[e.Key] = true
			s.got = append(s.got, e)
		}
	}
	return nil
}

// Events are the events got, each once, in the order of delivery.
func (s *Subscriber) Events() []entitlement.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]entitlement.Event(nil), s.got...)
}

// Tries is how many deliveries were tried.
func (s *Subscriber) Tries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tries
}
