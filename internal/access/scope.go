// Package access is the one place that says what a caller sees: a scope of visibility built by the
// API from the caller and taken by every store, the journal and the engine.
package access

import (
	"slices"
	"strconv"

	"github.com/google/uuid"
)

// Scope is what a caller sees. The zero value sees nothing: a store that got no scope returns
// nothing rather than everything. Only internal/api builds a scope (a test reads the sources).
type Scope struct {
	platform bool
	// org is the organization the scope lives in: nothing of another organization is seen, the
	// platform included
	org uuid.UUID
	// sole says org is the only organization of the installation now: the platform then sees every
	// agent without a condition on the organization, which keeps the plans of the journal as they were
	sole bool
	// owners are the accounts whose agents the caller sees as their own; a list, so that an
	// account and its teams fit the same SQL (owner_id = ANY(owners)) later
	owners  []uuid.UUID
	account uuid.UUID
	token   string
}

// ForPlatform is the platform: it sees and changes everything. account is who acts (the service
// account for a platform token).
func ForPlatform(account uuid.UUID) Scope {
	return Scope{platform: true, account: account, org: DefaultOrg}
}

// ForAccount is a person or a token with an owner: it sees the agents of the account.
func ForAccount(account uuid.UUID) Scope {
	return Scope{owners: []uuid.UUID{account}, account: account, org: DefaultOrg}
}

// ForService is a service token: it owns no agents and reads nothing; it only hands in runs.
func ForService(token string) Scope {
	return Scope{token: token, org: DefaultOrg}
}

// DefaultOrg is the organization every installation has: the one its data lived in before
// organizations existed (spec 021).
var DefaultOrg = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// In is the scope in organization org; a scope is in the default organization until told otherwise.
func (s Scope) In(org uuid.UUID) Scope {
	s.org = org
	return s
}

// Org is the organization of the scope.
func (s Scope) Org() uuid.UUID { return s.org }

// Sole is the scope knowing whether its organization is the only one of the installation; the API
// reads it with the caller, on every request.
func (s Scope) Sole(only bool) Scope {
	s.sole = only
	return s
}

// Everything says the scope sees every agent of the installation: the platform of its only
// organization. A query of runs may then leave the condition out; with a second organization it
// must not.
func (s Scope) Everything() bool { return s.platform && s.sole && s.org != uuid.Nil }

// Platform says whether the scope sees everything of its organization.
func (s Scope) Platform() bool { return s.platform }

// Owners are the accounts whose agents the scope sees; empty for the platform (it sees all) and for
// a service token (it sees none).
func (s Scope) Owners() []uuid.UUID { return slices.Clone(s.owners) }

// Account is who acts: the person, the owner of a token or the service account; uuid.Nil for a
// service token.
func (s Scope) Account() uuid.UUID { return s.account }

// Token is the name of the service token of the scope; empty otherwise.
func (s Scope) Token() string { return s.token }

// SeesAgent says whether an agent of this organization and owner is visible.
func (s Scope) SeesAgent(org, owner uuid.UUID) bool {
	if org != s.org || s.org == uuid.Nil {
		return false
	}
	return s.platform || owner != uuid.Nil && slices.Contains(s.owners, owner)
}

// AgentSeen is the SQL condition over the agents aliased a that the scope sees: the platform the
// agents of its organization, an account the agents it owns there, a service token none. arg takes a
// value and returns its placeholder, so the condition fits the numbering of the caller. Every query
// that decides what a caller sees takes this condition or AgentNameSeen; no other SQL in the core
// names owner_id for visibility (a test reads the sources).
func AgentSeen(a string, arg func(any) string, s Scope) string {
	if s.org == uuid.Nil || !s.platform && len(s.owners) == 0 {
		return "false"
	}
	cond := a + ".org_id = " + arg(s.org) + "::uuid"
	if !s.platform {
		cond += " AND " + a + ".owner_id = ANY(" + arg(slices.Clone(s.owners)) + "::uuid[])"
	}
	return "(" + cond + ")"
}

// AgentNameSeen is the SQL condition that col, the name of an agent, is of an agent the scope sees.
// The platform of the only organization sees every name: no condition.
func AgentNameSeen(col string, arg func(any) string, s Scope) string {
	if s.Everything() {
		return "true"
	}
	return col + " IN (SELECT sa.name FROM agents sa WHERE " + AgentSeen("sa", arg, s) + ")"
}

// RowSeen is the SQL condition over the rows aliased a of a table of an organization (org_id and
// agent columns: runs) that the scope sees: the platform the rows of its organization, by the
// organization of the row itself, so the index with org_id first serves it (spec 022); an account the
// rows of the agents it owns in its organization; a service token none. The policy of the table holds
// the same line behind it.
//
// The rows of an owner go by the agents alone: with org_id = $org beside them the planner takes the
// index of the organization for the whole window instead of the few agents (10 times slower, bench.md
// of 022). While a name of an agent is unique in the installation the agents are of the organization
// already; when it is unique in an organization only (S2), the key of the agent carries org_id.
func RowSeen(a string, arg func(any) string, s Scope) string {
	if s.org == uuid.Nil || !s.platform && len(s.owners) == 0 {
		return "false"
	}
	org := arg(s.org)
	if s.platform {
		return "(" + a + ".org_id = " + org + "::uuid)"
	}
	return "(" + a + ".agent IN (SELECT sa.name FROM agents sa WHERE sa.org_id = " + org +
		"::uuid AND sa.owner_id = ANY(" + arg(slices.Clone(s.owners)) + "::uuid[])))"
}

// Args numbers the values of a query: arg appends a value and returns its placeholder.
type Args []any

// Arg appends v and returns its placeholder.
func (a *Args) Arg(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}
