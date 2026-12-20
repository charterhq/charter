package access_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/testdb"
)

// tableClass says how a table belongs to an organization (spec 021, FR-005): directly (it has the
// organization or is its membership), through an agent (a row is of an agent, a run, an object or a
// version, so the scope of the agent cuts it), or to the installation (shared by every organization:
// accounts, settings of the core, the registry of integrations, the queue). A new table without a class
// fails: whoever adds it says whose it is.
var tableClass = map[string]string{
	"organizations": "direct", "organization_members": "direct", "agents": "direct", "entitlement_usage": "direct",
	"action_events": "direct", "action_subscribers": "installation", "entitlement_overrides": "direct",

	"agent_versions": "agent", "agent_version_files": "agent", "api_token_agents": "agent", "artifacts": "agent",
	"connection_live": "agent", "conversations": "agent", "conversation_files": "agent", "conversation_messages": "agent",
	"deliveries": "agent", "drafts": "agent", "idempotency": "agent", "journal_events": "agent", "journal_outbox": "agent",
	"object_events": "agent", "object_fields": "agent", "object_members": "agent", "objects": "agent",
	"run_instructions": "agent", "run_messages": "agent", "run_outcomes": "agent", "run_ratings": "agent",
	"run_sources": "agent", "run_step_bodies": "agent", "run_steps": "agent", "runs": "agent", "script_calls": "agent",
	"script_fair": "agent", "switches": "agent", "tool_access": "agent", "tool_calls_started": "agent", "waits": "agent",

	"accounts": "installation", "platform_roles": "installation", "sessions": "installation", "auth_logins": "installation",
	"api_token_owners": "installation", "audit": "installation", "goose_db_version": "installation",
	"http_endpoints": "installation", "integration_secrets": "installation", "integration_status": "installation",
	"integrations_state": "installation", "mcp_servers": "installation", "secret_bindings": "installation",
	"secret_values": "installation", "script_pools": "installation", "script_runners": "installation",
	"skill_snapshots": "installation", "skill_sources": "installation",
	"river_job": "installation", "river_leader": "installation", "river_migration": "installation",
	"river_notification": "installation", "river_queue": "installation",
	// spec 019: accesses of integrations are an owner's, by owner_account
	"integration_accesses": "direct", "integration_access_requests": "direct", "integration_canaries": "direct",
}

func TestEveryTableHasAClass(t *testing.T) {
	pool := testdb.New(t)
	rows, err := pool.Query(context.Background(), `SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no tables")
	}
	for _, n := range names {
		if _, ok := tableClass[n]; !ok {
			t.Errorf("table %s has no class: say whether it belongs to an organization directly, through an agent or to the installation", n)
		}
	}
}
