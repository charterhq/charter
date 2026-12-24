package access_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The second line (spec 022, FR-001): a query of runs without any condition on the organization, in
// the context of alpha, reads the runs of alpha only; without a label with two organizations it fails;
// a row of beta is not written in the context of alpha; over every organization both are read.
func TestRunsPolicy(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	bypassed(t, app)
	alpha, beta := orgs(t, owner)
	run := func(org uuid.UUID, agent string) {
		t.Helper()
		if _, err := app.Exec(testdb.Ctx(t, org), `
			INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
			SELECT gen_random_uuid(), v.id, v.agent, 's', 'c', '{}', 'done', now() FROM agent_versions v WHERE v.agent = $1`, agent); err != nil {
			t.Fatal(err)
		}
	}
	run(alpha, "agent-alpha")
	run(alpha, "agent-alpha")
	run(beta, "agent-beta")

	var n, foreign int
	if err := app.QueryRow(testdb.Ctx(t, alpha), `SELECT count(*), count(*) FILTER (WHERE org_id <> $1) FROM runs`, alpha).
		Scan(&n, &foreign); err != nil {
		t.Fatal(err)
	}
	if n != 2 || foreign != 0 {
		t.Fatalf("alpha reads %d runs, %d of another organization", n, foreign)
	}
	// the versions of beta are not seen in alpha; a run that names beta is refused there
	var betaVersion uuid.UUID
	if err := owner.QueryRow(tenant.Background(), `SELECT id FROM agent_versions WHERE agent = 'agent-beta'`).Scan(&betaVersion); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(testdb.Ctx(t, alpha), `SELECT count(*) FROM agent_versions WHERE id = $1`, betaVersion).Scan(&n); err != nil || n != 0 {
		t.Fatalf("alpha sees %d versions of beta: %v", n, err)
	}
	if _, err := app.Exec(testdb.Ctx(t, alpha), `
		INSERT INTO runs (id, org_id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		VALUES (gen_random_uuid(), $1, $2, 'agent-beta', 's', 'c', '{}', 'done', now())`, beta, betaVersion); err == nil ||
		!strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("a run of beta written in alpha: %v", err)
	}
	if _, err := app.Exec(testdb.Ctx(t, alpha), `UPDATE runs SET scenario = 'x'`); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(testdb.Ctx(t, beta), `SELECT count(*) FROM runs WHERE scenario = 'x'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("an update in alpha reached %d runs of beta: %v", n, err)
	}
	// without a label: the only organization is taken while there is one, with three it is an error
	err := app.QueryRow(context.Background(), `SELECT count(*) FROM runs`).Scan(&n)
	if err == nil || !strings.Contains(err.Error(), "charter: no organization in context") {
		t.Fatalf("runs without a label with three organizations: %d, %v", n, err)
	}
	if err := app.QueryRow(tenant.System(tenant.Background(), tenant.Installation), `SELECT count(*) FROM runs`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("over every organization: %d runs, %v", n, err)
	}
	// in system a run without its organization is refused rather than put somewhere
	if _, err := app.Exec(tenant.System(tenant.Background(), tenant.Installation), `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT gen_random_uuid(), v.id, v.agent, 's', 'c', '{}', 'done', now() FROM agent_versions v WHERE v.agent = 'agent-alpha'`); err == nil {
		t.Fatal("a run without an organization written over every organization")
	}
}

// One organization: a query without a label reads it, as an installation before 022 did.
func TestRunsPolicyOneOrganization(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	bypassed(t, app)
	agent(t, owner, tenant.DefaultOrg, "agent-default")
	// a pool outside the strict mode of the tests, as the core runs
	t.Setenv("CHARTER_TENANT_STRICT", "")
	app, err := db.Open(context.Background(), app.Config().ConnString(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	if _, err := app.Exec(context.Background(), `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT gen_random_uuid(), v.id, v.agent, 's', 'c', '{}', 'done', now() FROM agent_versions v`); err != nil {
		t.Fatal(err)
	}
	var org uuid.UUID
	if err := app.QueryRow(context.Background(), `SELECT org_id FROM runs`).Scan(&org); err != nil || org != tenant.DefaultOrg {
		t.Fatalf("the run of the only organization: %s, %v", org, err)
	}
}

// The pool labels a connection once per change of the organization, and the strict mode refuses a
// query without one.
func TestLabelOfConnection(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	alpha, beta := orgs(t, owner)
	var c testdb.Counter
	cfg := app.Config().Copy()
	cfg.MaxConns, cfg.ConnConfig.Tracer, cfg.AfterConnect = 1, &c, nil
	one, err := pgxpool.NewWithConfig(tenant.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	q := func(ctx context.Context) {
		t.Helper()
		var org *uuid.UUID
		if err := one.QueryRow(ctx, `SELECT nullif(current_setting('charter.org', true), '')::uuid`).Scan(&org); err != nil {
			t.Fatal(err)
		}
	}
	mark := c.N()
	q(testdb.Ctx(t, alpha))
	q(testdb.Ctx(t, alpha))
	q(testdb.Ctx(t, beta))
	q(tenant.Keep(tenant.Background()))
	if n := c.Since(mark); n != 6 {
		t.Fatalf("%d queries for 4 and 2 changes of the label: %v", n, c.SQL(mark))
	}

	t.Setenv("CHARTER_TENANT_STRICT", "1")
	strict, err := db.Open(tenant.Background(), app.Config().ConnString(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(strict.Close)
	if _, err := strict.Exec(context.Background(), `SELECT 1`); !errors.Is(err, db.ErrNoOrganization) {
		t.Fatalf("strict without a label: %v", err)
	}
	if _, err := strict.Exec(testdb.Ctx(t, alpha), `SELECT 1`); err != nil {
		t.Fatal(err)
	}
}

// bypassed skips a test of policies when the role of the tests passes them by (a superuser or
// BYPASSRLS): it would prove nothing. In CI that is a broken setup and fails.
func bypassed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var by bool
	if err := pool.QueryRow(tenant.Infra(tenant.Background()), `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	if !by {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatal("the role of the tests passes the policies by: the tests of isolation prove nothing")
	}
	t.Skip("the role of the tests passes the policies by")
}

// orgs makes organizations alpha and beta besides the default one, each with an agent of one version.
func orgs(t *testing.T, owner *pgxpool.Pool) (alpha, beta uuid.UUID) {
	t.Helper()
	alpha, beta = uuid.New(), uuid.New()
	for _, o := range []struct {
		id   uuid.UUID
		slug string
	}{{alpha, "alpha"}, {beta, "beta"}} {
		if _, err := owner.Exec(tenant.Background(), `INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)`, o.id, o.slug); err != nil {
			t.Fatal(err)
		}
		agent(t, owner, o.id, "agent-"+o.slug)
	}
	return alpha, beta
}

func agent(t *testing.T, owner *pgxpool.Pool, org uuid.UUID, name string) {
	t.Helper()
	ctx := tenant.Background()
	if _, err := owner.Exec(ctx, `INSERT INTO agents (name, team, org_id, owner_id) VALUES ($1, 't', $2, $3)`,
		name, org, testdb.Service(t, owner)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO agent_versions (id, org_id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), $2, $1, '1.0.0', 's', 'd', '{}', now())`, name, org); err != nil {
		t.Fatal(err)
	}
}
