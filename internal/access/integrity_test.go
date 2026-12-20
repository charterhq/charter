package access_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// orphans are the links between rows of organizations that no foreign key holds (spec 022): a row
// names an agent or a run by its name or id alone. Each query counts the rows whose organization is not
// the one of what they name; an agent of the default organization shared with the installation is
// named from every one.
var orphans = map[string]string{
	"runs → agents": `SELECT count(*) FROM runs r WHERE NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = r.agent
		AND (a.org_id = r.org_id OR a.visible_to = 'installation'))`,
	"objects → agents": `SELECT count(*) FROM objects o WHERE NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = o.agent
		AND (a.org_id = o.org_id OR a.visible_to = 'installation'))`,
	"deliveries → agents": `SELECT count(*) FROM deliveries d WHERE NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = d.agent
		AND (a.org_id = d.org_id OR a.visible_to = 'installation'))`,
	"journal_events → runs": `SELECT count(*) FROM journal_events j JOIN runs r ON r.id = j.run_id WHERE r.org_id <> j.org_id`,
	"script_calls → runs":   `SELECT count(*) FROM script_calls c JOIN runs r ON r.id = c.run_id WHERE r.org_id <> c.org_id`,
	"integration_access_requests → integration_accesses": `SELECT count(*) FROM integration_access_requests q
		JOIN integration_accesses a ON a.id = q.access_id WHERE a.org_id <> q.org_id`,
	"runs → agent_versions": `SELECT count(*) FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE v.org_id <> r.org_id AND NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = v.agent AND a.org_id = v.org_id
		AND a.visible_to = 'installation')`,
}

func countOrphans(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	out := map[string]int{}
	for name, q := range orphans {
		var n int
		if err := pool.QueryRow(tenant.System(context.Background(), tenant.Installation), q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n > 0 {
			out[name] = n
		}
	}
	return out
}

// The links without a foreign key hold on two organizations written as the core writes them, and the
// check finds a run written in another organization than its agent.
func TestIntegrityWithoutForeignKeys(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	alpha, beta := orgs(t, owner)
	for org, agent := range map[uuid.UUID]string{alpha: "agent-alpha", beta: "agent-beta"} {
		if _, err := app.Exec(tenant.With(context.Background(), org), `
			INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
			SELECT gen_random_uuid(), v.id, v.agent, 's', 'c', '{}', 'done', now() FROM agent_versions v WHERE v.agent = $1`, agent); err != nil {
			t.Fatal(err)
		}
	}
	if bad := countOrphans(t, owner); len(bad) > 0 {
		t.Fatalf("links across organizations: %v", bad)
	}
	// the owner of the schema passes the policies by: a run of beta's agent put in alpha
	if _, err := owner.Exec(tenant.System(context.Background(), tenant.Installation), `
		INSERT INTO runs (id, org_id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT gen_random_uuid(), $1, v.id, v.agent, 's', 'c', '{}', 'done', now() FROM agent_versions v WHERE v.agent = 'agent-beta'`, alpha); err != nil {
		t.Fatal(err)
	}
	if bad := countOrphans(t, owner); bad["runs → agents"] != 1 || bad["runs → agent_versions"] != 1 {
		t.Fatalf("a run across organizations not found: %v", bad)
	}
}

// The object a version was published from is of the version's organization: the key refuses one of
// another organization even to the owner of the schema, and removing the object keeps the version.
func TestSourceObjectOfAVersion(t *testing.T) {
	_, owner := testdb.NewOwned(t)
	alpha, beta := orgs(t, owner)
	sys := tenant.System(context.Background(), tenant.Installation)
	obj := uuid.New()
	if _, err := owner.Exec(sys, `INSERT INTO objects (id, org_id, agent, agent_version_id, connection, key, title, created_by)
		SELECT $1, $2, 'agent-beta', v.id, 'c', 'k', 't', 'ops' FROM agent_versions v WHERE v.agent = 'agent-beta'`, obj, beta); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(sys, `UPDATE agent_versions SET source_object = $1 WHERE agent = 'agent-alpha'`, obj); err == nil {
		t.Fatal("a version of alpha took an object of beta")
	}
	if _, err := owner.Exec(sys, `UPDATE agent_versions SET source_object = $1 WHERE agent = 'agent-beta'`, obj); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(sys, `DELETE FROM objects WHERE id = $1`, obj); err != nil {
		t.Fatal(err)
	}
	var org uuid.UUID
	var src *uuid.UUID
	if err := owner.QueryRow(sys, `SELECT org_id, source_object FROM agent_versions WHERE agent = 'agent-beta'`).Scan(&org, &src); err != nil ||
		org != beta || src != nil {
		t.Fatalf("the version after its object went: %s %v %v", org, src, err)
	}
	_ = alpha
}
