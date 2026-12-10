// Package access is the one place that says what a caller sees: a scope of visibility built by the
// API from the caller and taken by every store, the journal and the engine.
package access

import (
	"slices"

	"github.com/google/uuid"
)

// Scope is what a caller sees. The zero value sees nothing: a store that got no scope returns
// nothing rather than everything. Only internal/api builds a scope (a test reads the sources).
type Scope struct {
	platform bool
	// owners are the accounts whose agents the caller sees as their own; a list, so that an
	// account and its teams fit the same SQL (owner_id = ANY(owners)) later
	owners  []uuid.UUID
	account uuid.UUID
	token   string
}

// ForPlatform is the platform: it sees and changes everything. account is who acts (the service
// account for a platform token).
func ForPlatform(account uuid.UUID) Scope {
	return Scope{platform: true, account: account}
}

// ForAccount is a person or a token with an owner: it sees the agents of the account.
func ForAccount(account uuid.UUID) Scope {
	return Scope{owners: []uuid.UUID{account}, account: account}
}

// ForService is a service token: it owns no agents and reads nothing; it only hands in runs.
func ForService(token string) Scope {
	return Scope{token: token}
}

// Platform says whether the scope sees everything.
func (s Scope) Platform() bool { return s.platform }

// Owners are the accounts whose agents the scope sees; empty for the platform (it sees all) and for
// a service token (it sees none).
func (s Scope) Owners() []uuid.UUID { return slices.Clone(s.owners) }

// Account is who acts: the person, the owner of a token or the service account; uuid.Nil for a
// service token.
func (s Scope) Account() uuid.UUID { return s.account }

// Token is the name of the service token of the scope; empty otherwise.
func (s Scope) Token() string { return s.token }

// SeesOwner says whether an agent of this owner is visible.
func (s Scope) SeesOwner(owner uuid.UUID) bool {
	return s.platform || owner != uuid.Nil && slices.Contains(s.owners, owner)
}
