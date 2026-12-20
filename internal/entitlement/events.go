package entitlement

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SubscribersEnv lists the subscribers of action events, comma-separated.
const SubscribersEnv = "CHARTER_ACTION_SUBSCRIBERS"

var (
	subMu       sync.Mutex
	subscribers = map[string]func(Env) (Subscriber, error){}
)

// Subscribe makes a subscriber available under a name; a build that carries one calls it from init().
func Subscribe(name string, ctor func(Env) (Subscriber, error)) {
	subMu.Lock()
	defer subMu.Unlock()
	if _, ok := subscribers[name]; ok {
		panic(fmt.Sprintf("action subscriber %q is provided twice", name))
	}
	subscribers[name] = ctor
}

// OpenSubscribers makes the subscribers named in CHARTER_ACTION_SUBSCRIBERS; none by default. A name
// no package provides stops the start.
func OpenSubscribers(env Env) ([]Subscriber, error) {
	var out []Subscriber
	for _, name := range strings.Split(env.Getenv(SubscribersEnv), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		subMu.Lock()
		ctor, ok := subscribers[name]
		known := make([]string, 0, len(subscribers))
		for k := range subscribers {
			known = append(known, k)
		}
		subMu.Unlock()
		if !ok {
			slices.Sort(known)
			return nil, fmt.Errorf("%s: no subscriber %q in this build (known: %v)", SubscribersEnv, name, known)
		}
		s, err := ctor(env)
		if err != nil {
			return nil, fmt.Errorf("action subscriber %q: %w", name, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// Subscribed says events are written: some subscriber is configured.
func (p *Points) Subscribed() bool { return p != nil && len(p.subs) > 0 }

// Subscribers are the subscribers the points write events for.
func (p *Points) Subscribers() []Subscriber {
	if p == nil {
		return nil
	}
	return p.subs
}

// WithSubscribers are the points writing events for subs.
func (p *Points) WithSubscribers(subs []Subscriber) *Points {
	p.subs = subs
	return p
}

// Emit writes ev in tx, the transaction of the action: an action rolled back leaves no event. A key
// written already is not written again. Nothing is written without subscribers.
func (p *Points) Emit(ctx context.Context, tx pgx.Tx, ev Event) error {
	if !p.Subscribed() {
		return nil
	}
	q, err := json.Marshal(nonNil(ev.Quantities))
	if err != nil {
		return err
	}
	a, err := json.Marshal(nonNilAny(ev.Attrs))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO action_events (key, org_id, action, actor_account, actor_token, agent, object_id, run_id, quantities, attrs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (key, org_id) DO NOTHING`,
		ev.Key, ev.Org, ev.Action, nilUUID(ev.Account), ev.Token, ev.Agent, nilUUID(ev.Object), nilUUID(ev.Run), q, a)
	return err
}

func nilUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func nonNil(m map[string]float64) map[string]float64 {
	if m == nil {
		return map[string]float64{}
	}
	return m
}

func nonNilAny(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
