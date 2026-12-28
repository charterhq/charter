package access_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// tableKind says how a table belongs to an organization (spec 022, data-model.md): org – a row is of
// one organization, read and written in it only; append – as org-null, rows are only added (the
// audit log); org-shared – as org, and the rows of the agents the
// default organization shares with the installation are read everywhere; org-null – as org, a row
// without an organization is of the installation; installation – shared by every organization, no
// policy; accounts – its own policy; none – the queue and the versions of the schema. A new
// table without a kind fails: whoever adds it says whose it is.
var tableKind = map[string]string{
	"organizations": "org", "organization_members": "org", "entitlement_usage": "org", "entitlement_overrides": "org",
	"action_events": "org", "runs": "org", "run_steps": "org", "run_step_bodies": "org", "run_messages": "org",
	"run_outcomes": "org", "run_ratings": "org", "run_sources": "org", "run_instructions": "org", "objects": "org",
	"object_events": "org", "object_fields": "org", "object_members": "org", "conversations": "org",
	"conversation_files": "org", "conversation_messages": "org", "deliveries": "org", "idempotency": "org", "drafts": "org",
	"agent_drafts": "org", "conversation_events": "org", "conversation_memory": "org",
	"waits": "org", "artifacts": "org", "journal_events": "org", "journal_outbox": "org", "tool_calls_started": "org",
	"script_calls": "org", "script_fair": "org", "tool_access": "org", "api_token_agents": "org",
	"integration_accesses": "org", "system_connections": "org", "org_systems": "org", "system_keys": "org", "oauth_clients": "org", "key_sign_ins": "org", "sign_ins": "org", "system_choices": "org", "system_closed": "org", "draft_step_choices": "org", "account_systems": "org", "tool_changes": "org", "integration_access_requests": "org", "integration_canaries": "org",
	"webhooks": "org", "webhook_events": "org", "agent_acts": "org", "connection_places": "org", "messenger_places": "org", "messenger_people": "org", "trials": "org",

	"agents": "org-shared", "agent_versions": "org-shared", "agent_version_files": "org-shared", "switches": "org-shared",
	"connection_live": "org-shared",

	"secret_values": "org-null",

	"audit_log": "append",

	"accounts": "accounts",

	"mcp_servers": "installation", "integration_secrets": "installation", "secret_bindings": "installation",
	"skill_sources": "installation", "skill_snapshots": "installation", "script_pools": "installation",
	"http_endpoints": "installation", "integration_systems": "installation", "system_tools": "installation", "system_known": "installation", "system_stops": "installation", "core_replicas": "installation", "core_schema": "installation", "chat_refusals": "installation", "script_runners": "installation", "integrations_state": "installation",
	"integration_status": "installation", "sessions": "installation", "auth_logins": "installation",
	"platform_roles": "installation", "api_token_owners": "installation", "action_subscribers": "installation",

	"goose_db_version": "none", "river_job": "none", "river_leader": "none", "river_migration": "none",
	"river_notification": "none", "river_queue": "none",
}

// sharedColumn is the column of a table of kind org-shared that names the agent of a row.
var sharedColumn = map[string]string{
	"agents": "name", "agent_versions": "agent", "switches": "agent", "connection_live": "agent", "agent_version_files": "version_id",
}

// keyExceptions are unique indexes of tables of an organization without org_id that start with no
// uuid or identity: each says why it cannot hold rows of two organizations apart wrongly.
var keyExceptions = map[string]string{
	"run_sources_pkey":              "seq of a sequence: unique in the installation",
	"action_events_pkey":            "seq of a sequence: unique in the installation",
	"system_keys_values_name_key":   "a uuid of a connection or of the value itself is in it: unique in the installation",
	"oauth_clients_values_name_key": "a uuid of the value itself is in it: unique in the installation",
	"sign_ins_values_name_key":      "a uuid of the value itself is in it: unique in the installation",
	"sign_ins_state_hash_key":       "a random word: the browser comes back with nothing else, and the organization is not known yet",
	"organizations_slug_key":        "the address of an organization in the UI: unique in the installation",
}

type tableInfo struct {
	name            string
	rls, force      bool
	policies        int
	orgCol, orgNull bool
}

func tables(t *testing.T) map[string]tableInfo {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Infra(tenant.Background())
	rows, err := pool.Query(ctx, `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
		       (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'org_id' AND NOT a.attisdropped),
		       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'org_id' AND NOT a.attnotnull AND NOT a.attisdropped)
		FROM pg_class c WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]tableInfo{}
	for rows.Next() {
		var ti tableInfo
		if err := rows.Scan(&ti.name, &ti.rls, &ti.force, &ti.policies, &ti.orgCol, &ti.orgNull); err != nil {
			t.Fatal(err)
		}
		out[ti.name] = ti
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("no tables")
	}
	return out
}

func TestEveryTableHasAKind(t *testing.T) {
	for name, ti := range tables(t) {
		kind, ok := tableKind[name]
		if !ok {
			t.Errorf("table %s has no kind: say in tableKind whether it is of an organization, shared or of the installation", name)
			continue
		}
		switch kind {
		case "org", "org-shared", "org-null", "append", "accounts":
			if !ti.rls || !ti.force || ti.policies == 0 {
				t.Errorf("%s (%s): rls %v, force %v, %d policies", name, kind, ti.rls, ti.force, ti.policies)
			}
		default:
			if ti.rls || ti.policies > 0 {
				t.Errorf("%s (%s) has policies", name, kind)
			}
		}
		switch {
		case name == "organizations" || kind == "accounts" || kind == "installation" || kind == "none":
		case !ti.orgCol:
			t.Errorf("%s (%s) has no org_id", name, kind)
		case ti.orgNull != (kind == "org-null" || kind == "append"):
			t.Errorf("%s (%s): org_id nullable %v", name, kind, ti.orgNull)
		}
	}
	for name := range sharedColumn {
		if tableKind[name] != "org-shared" {
			t.Errorf("%s names its agent but is not org-shared", name)
		}
	}
	for name, kind := range tableKind {
		if kind == "org-shared" && sharedColumn[name] == "" {
			t.Errorf("%s is org-shared without the column of its agent", name)
		}
	}
}

// Every unique index of a table of an organization holds rows of two organizations apart:
// it has org_id, or starts with a uuid or an identity, which no two rows of the installation share.
func TestKeysOfOrganizations(t *testing.T) {
	pool := testdb.New(t)
	rows, err := pool.Query(tenant.Infra(tenant.Background()), `
		SELECT c.relname, i.relname,
		       EXISTS (SELECT 1 FROM unnest(x.indkey) k JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k WHERE a.attname = 'org_id'),
		       coalesce((SELECT a.atttypid = 'uuid'::regtype OR a.attidentity <> '' FROM pg_attribute a
		                 WHERE a.attrelid = c.oid AND a.attnum = x.indkey[0]), false)
		FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class c ON c.oid = x.indrelid
		WHERE x.indisunique AND c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	type idx struct {
		table, name   string
		org, uuidHead bool
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (idx, error) {
		var x idx
		return x, r.Scan(&x.table, &x.name, &x.org, &x.uuidHead)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if !strings.HasPrefix(tableKind[x.table], "org") || x.org || x.uuidHead {
			continue
		}
		if keyExceptions[x.name] == "" {
			t.Errorf("unique index %s of %s has no org_id and starts with no uuid: two organizations collide on it", x.name, x.table)
		}
	}
}
