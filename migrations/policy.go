package migrations

import (
	"context"
	"database/sql"
	"fmt"
)

// Kinds of tables of spec 022 (internal/access/tables_test.go keeps every table in one): what the
// policies of a table say about the organization of a row.
const (
	// KindOrg is a table of an organization: a row is read and written in its organization only.
	KindOrg = "org"
	// KindOrgShared is a table of an agent: as KindOrg, and the rows of the agents of the default
	// organization shared with the installation (agents.visible_to) are read everywhere.
	KindOrgShared = "org-shared"
	// KindOrgNull is KindOrg whose row without an organization belongs to the installation: read and
	// written over every organization only (secret_values).
	KindOrgNull = "org-null"
)

// sharedRead is what a table of KindOrgShared lets every organization read besides its own rows; no
// function is called per row (EGM-2): the names and versions of the shared agents are read once.
var sharedRead = map[string]string{
	"agents":              `visible_to = 'installation'`,
	"agent_versions":      `(org_id = (SELECT charter_default_org()) AND agent = ANY ((SELECT charter_shared_agents())::text[]))`,
	"switches":            `(org_id = (SELECT charter_default_org()) AND agent = ANY ((SELECT charter_shared_agents())::text[]))`,
	"connection_live":     `(org_id = (SELECT charter_default_org()) AND agent = ANY ((SELECT charter_shared_agents())::text[]))`,
	"agent_version_files": `version_id = ANY ((SELECT charter_shared_versions())::uuid[])`,
}

// policies makes the policies of table by its kind and forces them on the owner too. The policies
// of the table are made anew: running it twice leaves the same.
func policies(ctx context.Context, tx *sql.Tx, table, kind string) error {
	own := orgPolicy
	if table == "organizations" {
		own = `(SELECT charter_system()) OR id = (SELECT charter_org())`
	}
	stmts := []string{
		`DROP POLICY IF EXISTS ` + table + `_org ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_read ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_insert ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_update ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_delete ON ` + table,
	}
	switch kind {
	case KindOrg, KindOrgNull:
		stmts = append(stmts, `CREATE POLICY `+table+`_org ON `+table+` FOR ALL USING (`+own+`) WITH CHECK (`+own+`)`)
	case KindOrgShared:
		read, ok := sharedRead[table]
		if !ok {
			return fmt.Errorf("policies: %s is shared by no rule", table)
		}
		stmts = append(stmts,
			`CREATE POLICY `+table+`_read ON `+table+` FOR SELECT USING (`+own+` OR `+read+`)`,
			`CREATE POLICY `+table+`_insert ON `+table+` FOR INSERT WITH CHECK (`+own+`)`,
			`CREATE POLICY `+table+`_update ON `+table+` FOR UPDATE USING (`+own+`) WITH CHECK (`+own+`)`,
			`CREATE POLICY `+table+`_delete ON `+table+` FOR DELETE USING (`+own+`)`)
	default:
		return fmt.Errorf("policies: %s has no kind %q", table, kind)
	}
	stmts = append(stmts, `ALTER TABLE `+table+` ENABLE ROW LEVEL SECURITY`, `ALTER TABLE `+table+` FORCE ROW LEVEL SECURITY`)
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// noPolicies takes the policies of table away.
func noPolicies(ctx context.Context, tx *sql.Tx, table string) error {
	for _, s := range []string{
		`ALTER TABLE ` + table + ` NO FORCE ROW LEVEL SECURITY`,
		`ALTER TABLE ` + table + ` DISABLE ROW LEVEL SECURITY`,
		`DROP POLICY IF EXISTS ` + table + `_org ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_read ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_insert ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_update ON ` + table,
		`DROP POLICY IF EXISTS ` + table + `_delete ON ` + table,
	} {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}
