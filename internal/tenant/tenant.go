// Package tenant carries the organization a piece of work acts in, from a request or a job to the
// connection of the database: the pool of the core labels a connection with it before a query
// (charter.org, charter.mode), and the policies of the tables of an organization read the label (spec
// 022). The second line behind the conditions of the queries: a query that forgot its organization
// still reads only the rows of the label.
package tenant

import (
	"context"

	"github.com/google/uuid"
)

// DefaultOrg is the organization every installation has: the one its data lived in before
// organizations existed (spec 021).
var DefaultOrg = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// Reason says why work runs over every organization: the places that may are listed by a test
// (whitelist_test.go), each with its reason.
type Reason string

// The reasons of System.
const (
	// IntakeLookup finds the organization of an agent a message or an event is for, before anything
	// of the agent is read in it.
	IntakeLookup Reason = "intake_lookup"
	// Installation reads or writes what belongs to the installation as a whole: the number of
	// organizations in the status, the secrets and the accounts of the installation, the registry of
	// integrations.
	Installation Reason = "installation"
	// Login finds the caller of a request and writes the account of a person who logs in: the
	// organization of the request is what it finds.
	Login Reason = "login"
	// Startup loads what the core keeps in memory for every organization: limits, accesses,
	// values of secrets.
	Startup Reason = "startup"
	// Work finds work over every organization (schedules, deadlines, canaries, shipping, events,
	// retention, stopped organizations, calls of scripts); each piece is then done in its organization.
	Work Reason = "work"
	// Cleanup deletes what has outlived its time over every organization: the rows to delete are of
	// whatever organization they are.
	Cleanup Reason = "cleanup"
)

// Label is what the pool sets on a connection for a context.
type Label struct {
	// Org is the organization; uuid.Nil with System or without a label.
	Org uuid.UUID
	// System is work over every organization, for Reason.
	System bool
	Reason Reason
	// keep leaves the connection as it is: the caller is found before its organization is known.
	keep bool
	// infra is the infrastructure of the pool (Ping, LISTEN): it reads no table of an organization.
	infra bool
}

// Keep says the connection keeps the label it has.
func (l Label) Keep() bool { return l.keep || l.infra }

type ctxKey struct{}

// With is ctx acting in organization org. uuid.Nil is no label.
func With(ctx context.Context, org uuid.UUID) context.Context {
	if org == uuid.Nil {
		return context.WithValue(ctx, ctxKey{}, (*Label)(nil))
	}
	return context.WithValue(ctx, ctxKey{}, &Label{Org: org})
}

// System is ctx acting over every organization for reason: the policies let every row in, and a row
// written without its organization fails on NOT NULL rather than landing in some organization.
func System(ctx context.Context, reason Reason) context.Context {
	return context.WithValue(ctx, ctxKey{}, &Label{System: true, Reason: reason})
}

// Keep is ctx that leaves the label of the connection as it is: who calls is found before the
// organization of the request (internal/api/auth.go only).
func Keep(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, &Label{keep: true})
}

// Infra is ctx of the infrastructure of the pool: a ping or a connection that listens for
// notifications reads no table of an organization, so it needs no label.
func Infra(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, &Label{infra: true})
}

// From is the label of ctx; false without one. Within one organization of the installation a query
// without a label still works: the database takes the only organization (charter_org()).
func From(ctx context.Context) (Label, bool) {
	l, _ := ctx.Value(ctxKey{}).(*Label)
	if l == nil {
		return Label{}, false
	}
	return *l, true
}

// Org is the organization of ctx; uuid.Nil in System or without a label.
func Org(ctx context.Context) uuid.UUID {
	l, _ := From(ctx)
	return l.Org
}

// JobOrg is the organization a job of the queue acts in: a job queued before organizations carried
// none, and then the installation had one – the default.
func JobOrg(org uuid.UUID) uuid.UUID {
	if org == uuid.Nil {
		return DefaultOrg
	}
	return org
}

// Background is context.Background acting in the default organization: what a test passes as the
// caller, where a request of the API would pass the organization of its caller.
func Background() context.Context { return With(context.Background(), DefaultOrg) }
