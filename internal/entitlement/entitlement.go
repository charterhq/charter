// Package entitlement is the window through which an installation decides what may happen: every
// action that can be turned off, limited or counted has a name in one registry, and one resolver,
// plugged in at start, answers whether the action may happen. The core never knows why the answer is
// what it is: the open build answers yes to everything, other builds plug in their own resolver.
package entitlement

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
)

// Kind is what a name decides: a switch (yes or no), a gauge (a limit on what exists now, like
// agents) or a meter (a limit on what accumulates over a period, like runs per day).
type Kind int

const (
	Switch Kind = iota + 1
	Gauge
	Meter
)

func (k Kind) String() string {
	switch k {
	case Switch:
		return "switch"
	case Gauge:
		return "gauge"
	case Meter:
		return "meter"
	}
	return fmt.Sprintf("kind(%d)", int(k))
}

// Period is the window of a meter, in UTC: day is today, month is the last 30 days.
type Period string

const (
	Day   Period = "day"
	Month Period = "month"
)

// Per is what a limit is counted for.
type Per string

const (
	PerOrg     Per = "org"
	PerAgent   Per = "agent"
	PerAccount Per = "account"
)

// Failure is what an action gets when the resolver fails and gave no answer before.
type Failure int

const (
	Allow Failure = iota + 1
	Deny
)

func (f Failure) String() string {
	if f == Deny {
		return "deny"
	}
	return "allow"
}

// Def is a name of the registry. Names of the core allow on failure; commercial names deny.
type Def struct {
	Name        string
	Kind        Kind
	Periods     []Period // the windows a meter may be limited over
	Pers        []Per    // what a limit may be counted for
	Title       string   // the fallback text of the UI; the UI translates by Name
	Description string
	OnFailure   Failure
	// CutRunning would stop what started when a limit is reached; always false for now.
	CutRunning bool
	// Count counts what a gauge limits now, in the transaction of the action.
	Count func(ctx context.Context, q access.Querier, s Subject, per Per) (int64, error)
}

// Subject is who acts and on what: the context every answer is given for.
type Subject struct {
	Org     uuid.UUID
	Account uuid.UUID
	Token   string // the name of a token, never its value
	Admin   bool   // the platform role
	Agent   string
	Object  uuid.UUID
}

// Limit is a bound the resolver or the admin sets on a name.
type Limit struct {
	N      int64
	Period Period // empty for a gauge
	Per    Per
}

// Decision is the answer for one name.
type Decision struct {
	Allowed bool
	Limits  []Limit
}

// State is the state of an organization.
type State string

const (
	Active   State = "active"
	ReadOnly State = "read_only"
	Stopped  State = "stopped"
)

// Resolver answers whether an action may happen. Decide and OrgState answer from memory, without the
// network or the disk: the core gives them 50 ms. A resolver that needs a license key or a remote
// plan reads it in its constructor and refreshes it in a goroutine of its own.
type Resolver interface {
	Decide(ctx context.Context, name string, s Subject) (Decision, error)
	OrgState(ctx context.Context, org uuid.UUID) (State, error)
}

// Env is what a resolver or a subscriber gets at start.
type Env struct {
	Getenv func(string) string // config.Env: a variable or the file named by its _FILE twin
	Log    *slog.Logger
}

// Denied is the refusal of an action.
type Denied struct {
	Entitlement string
	Reason      string // "disabled" | "admin_only" | "limit" | "org_state"
	Source      string // "resolver" | "admin"
	Limit, Used int64
	Period      Period
	Per         Per
	State       State
}

func (d *Denied) Error() string {
	switch d.Reason {
	case "limit":
		return fmt.Sprintf("entitlement %s: limit %d reached (%d used)", d.Entitlement, d.Limit, d.Used)
	case "org_state":
		if d.Entitlement == "" {
			return fmt.Sprintf("the organization is %s", d.State)
		}
		return fmt.Sprintf("entitlement %s: the organization is %s", d.Entitlement, d.State)
	}
	return fmt.Sprintf("entitlement %s: %s", d.Entitlement, d.Reason)
}

// Event is what happened: an action for the subscribers, the meters of usage and the audit.
type Event struct {
	Key        string // the key that drops a repeated delivery
	Org        uuid.UUID
	Action     string
	Account    uuid.UUID
	Token      string
	Agent      string
	Object     uuid.UUID
	Run        uuid.UUID
	Quantities map[string]float64 // tokens_in, tokens_out, cost, ms, n
	Attrs      map[string]any
	At         time.Time
}

// Subscriber gets the events of actions at least once, in the order of transaction ids; it drops
// repeats by Event.Key.
type Subscriber interface {
	Name() string
	Deliver(ctx context.Context, events []Event) error
}
