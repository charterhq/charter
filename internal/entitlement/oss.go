package entitlement

import (
	"context"

	"github.com/google/uuid"
)

// OSS is the resolver of the open build: everything is allowed, nothing is limited, the organization
// is active. What an admin restricts is applied over it by the core.
type OSS struct{}

// Decide allows.
func (OSS) Decide(context.Context, string, Subject) (Decision, error) {
	return Decision{Allowed: true}, nil
}

// OrgState is active.
func (OSS) OrgState(context.Context, uuid.UUID) (State, error) { return Active, nil }
