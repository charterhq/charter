package access

import (
	"context"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/tenant"
)

// AgentKey names an agent in the installation: its name is unique in its organization only (spec 022).
// What the installation gives agents by name – the agents: lists and "*" of the integrations file –
// it gives the agents of the default organization, so an agent of another organization named like one
// of the platform gets none of it.
type AgentKey struct {
	Org  uuid.UUID
	Name string
}

// AgentOf is agent name in the organization of the work of ctx; without one (an installation of one
// organization) the default organization.
func AgentOf(ctx context.Context, name string) AgentKey {
	return AgentKey{Org: tenant.Org(ctx), Name: name}.Norm()
}

// DefaultAgent is agent name of the default organization: what the integrations file names.
func DefaultAgent(name string) AgentKey { return AgentKey{Org: DefaultOrg, Name: name} }

// Norm is the key with the default organization for none.
func (k AgentKey) Norm() AgentKey {
	if k.Org == uuid.Nil {
		k.Org = DefaultOrg
	}
	return k
}

// Default says whether the agent is of the default organization: the integrations file names it.
func (k AgentKey) Default() bool { return k.Norm().Org == DefaultOrg }
