package main

import (
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/tenant"
)

// agentd check of this release reads a database an earlier one made, before any migration, and leaves it as it is.
func TestNeighborCheck(t *testing.T) {
	earlier, base := os.Getenv("CHARTER_NEIGHBOR_AGENTD"), os.Getenv("CHARTER_TEST_DATABASE_URL")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	ctx := tenant.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	const name = "charter_neighbor_check"
	for _, q := range []string{"DROP DATABASE IF EXISTS " + name, "CREATE DATABASE " + name} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name) }()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	do := func(bin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "CHARTER_DATABASE_URL="+u.String())
		var errs strings.Builder
		cmd.Stderr = &errs
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", bin, args, err, errs.String())
		}
		return string(out)
	}
	do(earlier, "apply", "../../examples/ticket-triage")
	db, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	schema := func() (n int64) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT max(version_id) FROM goose_db_version`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := schema()
	if out := do(buildCore(t), "check"); !strings.Contains(out, "1 agents and 0 drafts") || !strings.Contains(out, "Nothing here stands in the way") {
		t.Errorf("%s", out)
	}
	if after := schema(); after != before {
		t.Errorf("the check migrated the database from %d to %d", before, after)
	}
}
