package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"
)

// Every row of an organization carries it (spec 022, S2): org_id on every table of an organization,
// keys of agents with org_id last (two organizations have an agent "support" each), the children of
// runs, objects and conversations bound to the organization of their parent, and the policies of
// the kinds of tables (policy.go). Three steps, each safe to run again:
//
//  1. a transaction: org_id with the default organization (no row is rewritten: before 022 there is
//     one), then DEFAULT charter_org(); rows of a second organization take the one of their parent;
//     agents.visible_to and the functions of shared agents;
//  2. the new unique indexes, concurrently;
//  3. a transaction: the keys swapped for the new indexes, foreign keys with the organization, the
//     policies; then the new foreign keys validated.
//
// Down works while the installation has one organization.

// orgTable is a table of an organization: its kind and where a row of it finds its organization.
type orgTable struct {
	name, kind string
	// from is the organization of an existing row, an expression over the table aliased t; empty
	// for a table that has org_id already
	from string
	// nullable: a row without an organization is of the installation (KindOrgNull)
	nullable bool
}

const (
	fromRun    = `(SELECT p.org_id FROM runs p WHERE p.id = t.run_id)`
	fromObject = `(SELECT p.org_id FROM objects p WHERE p.id = t.object_id)`
	fromAgent  = `(SELECT p.org_id FROM agents p WHERE p.name = t.agent)`
)

var orgTables = []orgTable{
	{"organizations", KindOrg, "", false},
	{"organization_members", KindOrg, "", false},
	{"entitlement_usage", KindOrg, "", false},
	{"entitlement_overrides", KindOrg, "", false},
	{"action_events", KindOrg, "", false},
	{"agents", KindOrgShared, "", false},
	{"runs", KindOrg, "", false},
	{"agent_versions", KindOrgShared, fromAgent, false},
	{"agent_version_files", KindOrgShared, `(SELECT p.org_id FROM agent_versions p WHERE p.id = t.version_id)`, false},
	{"switches", KindOrgShared, fromAgent, false},
	{"connection_live", KindOrgShared, fromAgent, false},
	{"api_token_agents", KindOrg, fromAgent, false},
	{"tool_access", KindOrg, fromAgent, false},
	{"objects", KindOrg, fromAgent, false},
	{"object_events", KindOrg, fromObject, false},
	{"object_fields", KindOrg, fromObject, false},
	{"object_members", KindOrg, fromObject, false},
	{"conversations", KindOrg, fromObject, false},
	{"conversation_files", KindOrg, fromObject, false},
	{"conversation_messages", KindOrg, fromAgent, false},
	{"deliveries", KindOrg, fromRun, false},
	{"idempotency", KindOrg, fromRun, false},
	{"drafts", KindOrg, fromRun, false},
	{"waits", KindOrg, fromRun, false},
	{"artifacts", KindOrg, fromRun, false},
	{"journal_events", KindOrg, fromAgent, false},
	{"journal_outbox", KindOrg, fromRun, false},
	{"run_steps", KindOrg, fromRun, false},
	{"run_step_bodies", KindOrg, fromRun, false},
	{"run_messages", KindOrg, fromRun, false},
	{"run_outcomes", KindOrg, fromRun, false},
	{"run_ratings", KindOrg, fromRun, false},
	{"run_sources", KindOrg, fromRun, false},
	{"run_instructions", KindOrg, `'00000000-0000-0000-0000-000000000001'::uuid`, false},
	{"tool_calls_started", KindOrg, fromRun, false},
	{"script_calls", KindOrg, fromAgent, false},
	{"script_fair", KindOrg, fromAgent, false},
	{"integration_accesses", KindOrg, fromAgent, false},
	{"integration_access_requests", KindOrg, `(SELECT p.org_id FROM integration_accesses p WHERE p.id = t.access_id)`, false},
	{"integration_canaries", KindOrg, fromAgent, false},
	{"secret_values", KindOrgNull, `(SELECT p.org_id FROM integration_accesses p WHERE t.name LIKE 'acc-' || p.id || '-%')`, true},
}

// orgKey is a unique key of a table of an organization that gets org_id as its last column.
type orgKey struct {
	table, name string
	// kind: "pkey", "unique" (a constraint) or "index" (a unique index)
	kind  string
	cols  string // the columns of the old key
	where string // of a partial index
}

var orgKeys = []orgKey{
	{"agents", "agents_pkey", "pkey", "name", ""},
	{"agents", "agents_alias_idx", "index", "lower(alias)", "alias <> ''"},
	{"agent_versions", "agent_versions_agent_version_key", "unique", "agent, version", ""},
	{"switches", "switches_pkey", "pkey", "agent, connection", ""},
	{"connection_live", "connection_live_pkey", "pkey", "agent, connection", ""},
	{"api_token_agents", "api_token_agents_pkey", "pkey", "token, agent", ""},
	{"tool_access", "tool_access_pkey", "pkey", "agent, server, ref, function", ""},
	{"objects", "objects_agent_key_key", "unique", "agent, key", ""},
	{"deliveries", "deliveries_pkey", "pkey", "agent, source, delivery_id", ""},
	{"idempotency", "idempotency_pkey", "pkey", "key", ""},
	{"action_events", "action_events_key_key", "unique", "key", ""},
	{"run_instructions", "run_instructions_pkey", "pkey", "hash", ""},
	{"integration_accesses", "integration_accesses_agent_integration_key", "unique", "agent, integration", ""},
	{"integration_canaries", "integration_canaries_pkey", "pkey", "agent, integration", ""},
	{"script_fair", "script_fair_pkey", "pkey", "agent", ""},
	{"secret_values", "secret_values_pkey", "pkey", "name", ""},
}

func (k orgKey) newIndex() string { return k.name + "_org" }

func (k orgKey) create() string {
	nulls := ""
	if k.table == "secret_values" {
		nulls = " NULLS NOT DISTINCT"
	}
	where := ""
	if k.where != "" {
		where = " WHERE " + k.where
	}
	return `CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS ` + k.newIndex() + ` ON ` + k.table + ` (` + k.cols + `, org_id)` + nulls + where
}

// parents are the tables whose id the children name together with the organization (A55).
var parents = []string{"runs", "objects", "conversations"}

// orgFK is a foreign key that gets the organization: (org_id, cols) to (org_id, refCols) of ref, or
// (cols, org_id) to (refCols, org_id) for the keys of agents.
type orgFK struct {
	table, name, cols, ref, refCols, onDelete string
	last                                      bool // org_id last, as in the keys of agents
}

var orgFKs = []orgFK{
	{"agent_versions", "agent_versions_agent_fkey", "agent", "agents", "name", "", true},
	{"switches", "switches_agent_fkey", "agent", "agents", "name", "", true},
	{"api_token_agents", "api_token_agents_agent_fkey", "agent", "agents", "name", "", true},
	{"connection_live", "connection_live_agent_fkey", "agent", "agents", "name", "", true},
	{"integration_canaries", "integration_canaries_agent_integration_fkey", "agent, integration", "integration_accesses", "agent, integration", "CASCADE", true},
	{"runs", "runs_object_id_fkey", "object_id", "objects", "id", "", false},
	{"run_steps", "run_steps_run_id_fkey", "run_id", "runs", "id", "", false},
	{"deliveries", "deliveries_run_id_fkey", "run_id", "runs", "id", "", false},
	{"idempotency", "idempotency_run_id_fkey", "run_id", "runs", "id", "", false},
	{"drafts", "drafts_run_id_fkey", "run_id", "runs", "id", "", false},
	{"waits", "waits_run_id_fkey", "run_id", "runs", "id", "", false},
	{"artifacts", "artifacts_run_id_fkey", "run_id", "runs", "id", "", false},
	{"journal_outbox", "journal_outbox_run_id_fkey", "run_id", "runs", "id", "", false},
	{"conversation_messages", "conversation_messages_run_id_fkey", "run_id", "runs", "id", "", false},
	{"object_fields", "object_fields_run_id_fkey", "run_id", "runs", "id", "", false},
	{"run_outcomes", "run_outcomes_run_id_fkey", "run_id", "runs", "id", "", false},
	{"run_ratings", "run_ratings_run_id_fkey", "run_id", "runs", "id", "", false},
	{"tool_calls_started", "tool_calls_started_run_id_fkey", "run_id", "runs", "id", "", false},
	{"run_sources", "run_sources_run_id_fkey", "run_id", "runs", "id", "", false},
	{"run_messages", "run_messages_run_id_fkey", "run_id", "runs", "id", "", false},
	{"object_members", "object_members_object_id_fkey", "object_id", "objects", "id", "", false},
	{"object_fields", "object_fields_object_id_fkey", "object_id", "objects", "id", "", false},
	{"conversations", "conversations_object_id_fkey", "object_id", "objects", "id", "", false},
	{"object_events", "object_events_object_id_fkey", "object_id", "objects", "id", "", false},
	{"conversation_files", "conversation_files_object_id_fkey", "object_id", "objects", "id", "CASCADE", false},
	{"conversation_files", "conversation_files_conversation_id_fkey", "conversation_id", "conversations", "id", "CASCADE", false},
}

// add is the key with the organization: a row moved to another organization takes its children with
// it (ON UPDATE CASCADE), so they never part.
func (f orgFK) add() string {
	cols, ref := "org_id, "+f.cols, "org_id, "+f.refCols
	if f.last {
		cols, ref = f.cols+", org_id", f.refCols+", org_id"
	}
	return f.constraint(cols, ref) + ` ON UPDATE CASCADE NOT VALID`
}

func (f orgFK) old() string { return f.constraint(f.cols, f.refCols) }

func (f orgFK) constraint(cols, ref string) string {
	s := `ALTER TABLE ` + f.table + ` ADD CONSTRAINT ` + f.name + ` FOREIGN KEY (` + cols + `) REFERENCES ` + f.ref + ` (` + ref + `)`
	if f.onDelete != "" {
		s += ` ON DELETE ` + f.onDelete
	}
	return s
}

// sharedFuncs are the functions of shared agents and of names (charter_* get EXECUTE in db.Grant).
const sharedFuncs = `
CREATE OR REPLACE FUNCTION charter_shared_agents() RETURNS text[] LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
    SELECT coalesce(array_agg(name), '{}') FROM agents WHERE visible_to = 'installation'
$$;
CREATE OR REPLACE FUNCTION charter_shared_versions() RETURNS uuid[] LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
    SELECT coalesce(array_agg(v.id), '{}') FROM agent_versions v
    WHERE v.org_id = charter_default_org() AND v.agent = ANY (charter_shared_agents())
$$;
CREATE OR REPLACE FUNCTION charter_agent_visible(org uuid, agent text) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT org = charter_org() OR (org = charter_default_org() AND agent = ANY (charter_shared_agents()))
$$;
-- whether the name of an agent is free: in an organization, no shared agent has it; for a shared
-- agent, no other organization has an agent of the name. Only the names of shared agents come out.
CREATE OR REPLACE FUNCTION charter_agent_name_free(agent text, shared boolean) RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
    SELECT CASE WHEN shared THEN NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = agent AND a.org_id <> charter_default_org())
                ELSE NOT EXISTS (SELECT 1 FROM agents a WHERE a.name = agent AND a.visible_to = 'installation') END
$$;
REVOKE EXECUTE ON FUNCTION charter_shared_agents(), charter_shared_versions(), charter_agent_visible(uuid, text),
    charter_agent_name_free(text, boolean) FROM PUBLIC;
-- the trigger of 00040 adds an account to the default organization over every organization: an
-- account appears at a login, before any organization of the request
CREATE OR REPLACE FUNCTION organization_join() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
BEGIN
    INSERT INTO organization_members (org_id, account_id)
    VALUES ('00000000-0000-0000-0000-000000000001', NEW.id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$`

var orgEverywhere = goose.NewGoMigration(53,
	&goose.GoFunc{RunDB: orgEverywhereUp},
	&goose.GoFunc{RunDB: orgEverywhereDown})

func orgEverywhereUp(ctx context.Context, db *sql.DB) error {
	var orgs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM organizations`).Scan(&orgs); err != nil {
		return err
	}
	// 1. the column, its default, the rows of other organizations, shared agents
	stmts := []string{
		`ALTER TABLE agents ADD COLUMN IF NOT EXISTS visible_to text NOT NULL DEFAULT 'org'`,
		`ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_visible_to_check`,
		`ALTER TABLE agents ADD CONSTRAINT agents_visible_to_check CHECK (visible_to IN ('org', 'installation')
			AND (visible_to = 'org' OR org_id = '00000000-0000-0000-0000-000000000001'))`,
	}
	for _, t := range orgTables {
		if t.name == "organizations" {
			continue
		}
		if t.nullable {
			stmts = append(stmts, `ALTER TABLE `+t.name+` ADD COLUMN IF NOT EXISTS org_id uuid`)
		} else {
			stmts = append(stmts, `ALTER TABLE `+t.name+` ADD COLUMN IF NOT EXISTS org_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000001'`)
		}
		switch {
		case t.nullable:
			stmts = append(stmts, `UPDATE `+t.name+` t SET org_id = `+t.from+` WHERE org_id IS NULL AND `+t.from+` IS NOT NULL`)
		case t.from != "" && orgs > 1:
			stmts = append(stmts, `UPDATE `+t.name+` t SET org_id = `+t.from+` WHERE `+t.from+` IS NOT NULL AND org_id <> `+t.from)
		}
		stmts = append(stmts, `ALTER TABLE `+t.name+` ALTER COLUMN org_id SET DEFAULT charter_org()`)
	}
	stmts = append(stmts, sharedFuncs)
	// the organization of a row of a member or a limit is always named
	for _, t := range []string{"organization_members", "entitlement_usage", "entitlement_overrides"} {
		stmts = append(stmts, `ALTER TABLE `+t+` ALTER COLUMN org_id DROP DEFAULT`)
	}
	if err := inTx(ctx, db, stmts...); err != nil {
		return err
	}

	// 2. the new keys next to the old ones
	for _, k := range orgKeys {
		if err := concurrently(ctx, db, k.newIndex(), k.create()); err != nil {
			return err
		}
	}
	for _, p := range parents {
		if err := concurrently(ctx, db, p+"_org_id_key",
			`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS `+p+`_org_id_key ON `+p+` (org_id, id)`); err != nil {
			return err
		}
	}

	// 3. the swap, the foreign keys and the policies in one short transaction
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var swap []string
	for _, f := range orgFKs {
		swap = append(swap, `ALTER TABLE `+f.table+` DROP CONSTRAINT IF EXISTS `+f.name)
	}
	for _, k := range orgKeys {
		swap = append(swap, k.swapIn()...)
	}
	for _, f := range orgFKs {
		swap = append(swap, f.add())
	}
	for _, s := range swap {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	for _, t := range orgTables {
		if err := policies(ctx, tx, t.name, t.kind); err != nil {
			return err
		}
	}
	if err := accountsPolicy(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, f := range orgFKs {
		if _, err := db.ExecContext(ctx, `ALTER TABLE `+f.table+` VALIDATE CONSTRAINT `+f.name); err != nil {
			return fmt.Errorf("validate %s: %w", f.name, err)
		}
	}
	return nil
}

// swapIn makes the new index the key of the old name; swapOut brings the old key back.
func (k orgKey) swapIn() []string {
	switch k.kind {
	case "pkey", "unique":
		s := []string{`ALTER TABLE ` + k.table + ` DROP CONSTRAINT IF EXISTS ` + k.name}
		if k.table == "secret_values" { // a key of a value of the installation has no organization: an index
			return append(s, `ALTER INDEX `+k.newIndex()+` RENAME TO secret_values_name_org_key`)
		}
		what := "PRIMARY KEY"
		if k.kind == "unique" {
			what = "UNIQUE"
		}
		return append(s, `ALTER TABLE `+k.table+` ADD CONSTRAINT `+k.name+` `+what+` USING INDEX `+k.newIndex())
	default:
		return []string{`DROP INDEX IF EXISTS ` + k.name, `ALTER INDEX ` + k.newIndex() + ` RENAME TO ` + k.name}
	}
}

func (k orgKey) swapOut() []string {
	where := ""
	if k.where != "" {
		where = " WHERE " + k.where
	}
	switch {
	case k.table == "secret_values":
		return []string{`DROP INDEX IF EXISTS secret_values_name_org_key`, `ALTER TABLE secret_values ADD CONSTRAINT secret_values_pkey PRIMARY KEY (name)`}
	case k.kind == "pkey":
		return []string{`ALTER TABLE ` + k.table + ` DROP CONSTRAINT IF EXISTS ` + k.name,
			`ALTER TABLE ` + k.table + ` ADD CONSTRAINT ` + k.name + ` PRIMARY KEY (` + k.cols + `)`}
	case k.kind == "unique":
		return []string{`ALTER TABLE ` + k.table + ` DROP CONSTRAINT IF EXISTS ` + k.name,
			`ALTER TABLE ` + k.table + ` ADD CONSTRAINT ` + k.name + ` UNIQUE (` + k.cols + `)`}
	default:
		return []string{`DROP INDEX IF EXISTS ` + k.name, `CREATE UNIQUE INDEX ` + k.name + ` ON ` + k.table + ` (` + k.cols + `)` + where}
	}
}

// accountsPolicy: an account is seen and changed by the organizations it is a member of; the service
// account, which owns the agents of the platform, by everyone (A51). Any work may add an account: it
// joins an organization after its row exists (the trigger of 00040, the members of S3), and adding
// reads nothing.
func accountsPolicy(ctx context.Context, tx *sql.Tx) error {
	const own = `(SELECT charter_system()) OR (issuer = 'charter' AND subject = 'platform')
		OR id IN (SELECT m.account_id FROM organization_members m WHERE m.org_id = (SELECT charter_org()))`
	for _, s := range []string{
		`DROP POLICY IF EXISTS accounts_org ON accounts`,
		`DROP POLICY IF EXISTS accounts_insert ON accounts`,
		`CREATE POLICY accounts_org ON accounts FOR ALL USING (` + own + `) WITH CHECK (` + own + `)`,
		`CREATE POLICY accounts_insert ON accounts FOR INSERT WITH CHECK (true)`,
		`ALTER TABLE accounts ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE accounts FORCE ROW LEVEL SECURITY`,
	} {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

func orgEverywhereDown(ctx context.Context, db *sql.DB) error {
	var orgs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM organizations`).Scan(&orgs); err != nil {
		return err
	}
	if orgs > 1 {
		return fmt.Errorf("%d organizations: down to before 00053 would merge their agents, keeps one organization only", orgs)
	}
	stmts := []string{
		`ALTER TABLE accounts NO FORCE ROW LEVEL SECURITY`, `ALTER TABLE accounts DISABLE ROW LEVEL SECURITY`,
		`DROP POLICY IF EXISTS accounts_org ON accounts`, `DROP POLICY IF EXISTS accounts_insert ON accounts`,
	}
	for _, f := range orgFKs {
		stmts = append(stmts, `ALTER TABLE `+f.table+` DROP CONSTRAINT IF EXISTS `+f.name)
	}
	for i := len(orgKeys) - 1; i >= 0; i-- {
		stmts = append(stmts, orgKeys[i].swapOut()...)
	}
	for _, f := range orgFKs {
		stmts = append(stmts, f.old())
	}
	for _, p := range parents {
		stmts = append(stmts, `DROP INDEX IF EXISTS `+p+`_org_id_key`)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, t := range orgTables {
		if t.name == "runs" {
			continue // its policy is of 00052
		}
		if err := noPolicies(ctx, tx, t.name); err != nil {
			return err
		}
	}
	for _, t := range orgTables {
		switch {
		case t.name == "agents":
			// back to the default of 021
			stmts = append(stmts, `ALTER TABLE agents ALTER COLUMN org_id SET DEFAULT '00000000-0000-0000-0000-000000000001'`)
		case t.from != "":
			stmts = append(stmts, `ALTER TABLE `+t.name+` DROP COLUMN IF EXISTS org_id`)
		}
	}
	stmts = append(stmts,
		`ALTER TABLE action_events ALTER COLUMN org_id DROP DEFAULT`,
		`ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_visible_to_check`,
		`ALTER TABLE agents DROP COLUMN IF EXISTS visible_to`,
		`DROP FUNCTION IF EXISTS charter_agent_name_free(text, boolean)`,
		`DROP FUNCTION IF EXISTS charter_agent_visible(uuid, text)`,
		`DROP FUNCTION IF EXISTS charter_shared_versions()`,
		`DROP FUNCTION IF EXISTS charter_shared_agents()`,
		`CREATE OR REPLACE FUNCTION organization_join() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO organization_members (org_id, account_id)
    VALUES ('00000000-0000-0000-0000-000000000001', NEW.id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$`)
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", strings.TrimSpace(s), err)
		}
	}
	return tx.Commit()
}
