package run_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// A message without a caller goes to the organization of its agent. Two organizations with an agent
// of the same name are told apart by the connection granted in one of them; a connection that tells
// them apart in neither, or in both, refuses the message instead of handing it to either.
func TestMessageFindsTheOrganizationOfItsAgent(t *testing.T) {
	_, owner := testdb.NewOwned(t)
	sys := tenant.System(context.Background(), tenant.Installation)
	alpha, beta := uuid.New(), uuid.New()
	svc := testdb.Service(t, owner)
	for _, o := range []struct {
		id   uuid.UUID
		slug string
	}{{alpha, "alpha"}, {beta, "beta"}} {
		if _, err := owner.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)`, o.id, o.slug); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(sys, `INSERT INTO agents (name, team, org_id, owner_id) VALUES ('support', 't', $1, $2)`, o.id, svc); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(sys, `INSERT INTO agent_versions (id, org_id, agent, version, git_sha, digest, package, applied_at)
			VALUES (gen_random_uuid(), $1, 'support', '1.0.0', 's', 'd', '{}', now())`, o.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := owner.Exec(sys, `INSERT INTO agents (name, team, org_id, owner_id) VALUES ('desk', 't', $1, $2)`, alpha, svc); err != nil {
		t.Fatal(err)
	}
	grant := func(org uuid.UUID, conn string) {
		t.Helper()
		if _, err := owner.Exec(sys, `INSERT INTO connection_live (agent, connection, org_id, version_id, mode, surface, approved_by, approved_at)
			SELECT 'support', $2, $1, v.id, 'live', '{}', $3, now() FROM agent_versions v WHERE v.org_id = $1 AND v.agent = 'support'`, org, conn, svc); err != nil {
			t.Fatal(err)
		}
	}
	grant(beta, "chat")
	grant(alpha, "both")
	grant(beta, "both")
	in := func(agent, conn string) (uuid.UUID, error) {
		ctx, err := run.InAgentOrg(owner, context.Background(), agent, conn)
		return tenant.Org(ctx), err
	}
	if org, err := in("desk", ""); err != nil || org != alpha {
		t.Fatalf("one agent of the name: %s %v", org, err)
	}
	if org, err := in("support", "chat"); err != nil || org != beta {
		t.Fatalf("the connection of beta: %s %v", org, err)
	}
	for _, conn := range []string{"", "nowhere", "both"} {
		if _, err := in("support", conn); !errors.Is(err, run.ErrAgentNotFound) {
			t.Fatalf("support by %q: %v", conn, err)
		}
	}
}
