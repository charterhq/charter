package db_test

import (
	"testing"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The roles of spec 022: the owner migrates and grants, the role of the core owns nothing, works on
// rows only, and finds out a migration is pending instead of trying it.
func TestRoles(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	ctx := tenant.Background()
	if owns, err := db.OwnsSchema(ctx, owner); err != nil || !owns {
		t.Fatalf("the owner owns the schema: %v %v", owns, err)
	}
	if owns, err := db.OwnsSchema(ctx, app); err != nil || owns {
		t.Fatalf("the role of the core owns the schema: %v %v", owns, err)
	}
	if pending, err := db.Pending(ctx, app); err != nil || pending {
		t.Fatalf("pending after migrate: %v %v", pending, err)
	}
	// granting again changes nothing and fails on nothing
	if err := db.Grant(ctx, owner, testdb.AppRole); err != nil {
		t.Fatal(err)
	}
	// rows and the functions of the policies, but no table of its own
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM agents`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(ctx, `SELECT count(*) FROM runs WHERE org_id = charter_org()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(tenant.Infra(ctx), `CREATE TABLE mine (id int)`); err == nil {
		t.Fatal("the role of the core creates a table")
	}
	if _, err := app.Exec(ctx, `ALTER TABLE runs NO FORCE ROW LEVEL SECURITY`); err == nil {
		t.Fatal("the role of the core lifts the policy of runs")
	}
	// nor puts a function of its own in public, even where PUBLIC may create there (before PostgreSQL 15)
	for _, grant := range []string{`GRANT CREATE ON SCHEMA public TO PUBLIC`, `GRANT CREATE ON SCHEMA public TO ` + testdb.AppRole} {
		if _, err := owner.Exec(tenant.Infra(ctx), grant); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Grant(ctx, owner, testdb.AppRole); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(tenant.Infra(ctx), `CREATE FUNCTION mine() RETURNS uuid LANGUAGE sql AS 'SELECT NULL::uuid'`); err == nil {
		t.Fatal("the role of the core creates a function in public")
	}
	// a migration the owner has not applied yet: the role of the core sees it pending
	p := provider(t, owner)
	if _, err := p.DownTo(ctx, 51); err != nil {
		t.Fatal(err)
	}
	if pending, err := db.Pending(ctx, app); err != nil || !pending {
		t.Fatalf("pending after down: %v %v", pending, err)
	}
	if err := db.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if pending, err := db.Pending(ctx, app); err != nil || pending {
		t.Fatalf("pending after up: %v %v", pending, err)
	}
}
