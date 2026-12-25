package registry_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// twoOrgs makes organizations alpha and beta besides the default one.
func twoOrgs(t *testing.T, owner *pgxpool.Pool) (alpha, beta uuid.UUID) {
	t.Helper()
	alpha, beta = uuid.New(), uuid.New()
	for id, slug := range map[uuid.UUID]string{alpha: "alpha", beta: "beta"} {
		if _, err := owner.Exec(tenant.Background(), `INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)`, id, slug); err != nil {
			t.Fatal(err)
		}
	}
	return alpha, beta
}

// Names of agents per organization (spec 022): two organizations have a support each; the name of an
// agent the default organization shares is taken everywhere, from either side.
func TestNamesOfOrganizations(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	testdb.Service(t, owner)
	alpha, beta := twoOrgs(t, owner)
	in := func(org uuid.UUID) context.Context { return tenant.With(tenant.Background(), org) }
	apply := func(org uuid.UUID, name string) error {
		_, err := registry.Apply(in(org), app, registry.Agent{Name: name, Team: "t"}, "1.0.0", "s", []byte(`{}`))
		return err
	}
	for _, org := range []uuid.UUID{alpha, beta} {
		if err := apply(org, "support"); err != nil {
			t.Fatalf("support in %s: %v", org, err)
		}
	}
	var n int
	if err := owner.QueryRow(tenant.Background(), `SELECT count(*) FROM agents WHERE name = 'support'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d agents support: %v", n, err)
	}
	// the default organization shares builder: beta may not take the name, nor share it back
	if err := apply(tenant.DefaultOrg, "builder"); err != nil {
		t.Fatal(err)
	}
	if err := share(in(tenant.DefaultOrg), app, "builder", audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if err := apply(beta, "builder"); !errors.Is(err, registry.ErrNameTaken) {
		t.Fatalf("builder in beta: %v", err)
	}
	if err := share(in(beta), app, "support", audit.Actor{Name: "ops"}); !errors.Is(err, registry.ErrNameTaken) &&
		!errors.Is(err, registry.ErrShareDefault) {
		t.Fatalf("beta shares: %v", err)
	}
	// a name another organization has is not shared
	if err := apply(tenant.DefaultOrg, "support"); err != nil {
		t.Fatal(err)
	}
	if err := share(in(tenant.DefaultOrg), app, "support", audit.Actor{Name: "ops"}); !errors.Is(err, registry.ErrNameTaken) {
		t.Fatalf("share a name of alpha and beta: %v", err)
	}
	// beta sees builder, not alpha's support
	if err := app.QueryRow(in(beta), `SELECT count(*) FROM agents WHERE name IN ('builder', 'support')`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("beta sees %d of builder and its support: %v", n, err)
	}
	// each apply is in the log of its organization; a refused share leaves none
	var applied, shared int
	if err := owner.QueryRow(tenant.Background(), `SELECT
		count(*) FILTER (WHERE action = 'package.apply' AND target = 'support' AND org_id IN ($1, $2) AND actor_kind = 'system' AND source = 'cli'),
		count(*) FILTER (WHERE action = 'agent.visible_to') FROM audit_log`, alpha, beta).Scan(&applied, &shared); err != nil || applied != 2 || shared != 1 {
		t.Fatalf("the log: %d applies of support, %d shares: %v", applied, shared, err)
	}
}

// The race of the two sides: alpha creates race while the default organization shares
// its race; the lock on the name lets one through and the other gets name_taken.
func TestSharedNameRace(t *testing.T) {
	app, owner := testdb.NewOwned(t)
	testdb.Service(t, owner)
	alpha, _ := twoOrgs(t, owner)
	def := tenant.With(tenant.Background(), tenant.DefaultOrg)
	if _, err := registry.Apply(def, app, registry.Agent{Name: "race", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	ctx := tenant.With(tenant.Background(), alpha)
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: "race", Team: "t"}, "1.0.0", "s", "", []byte(`{}`), registry.Origin{}); err != nil {
		t.Fatal(err)
	}
	shared := make(chan error, 1)
	go func() { shared <- share(def, app, "race", audit.Actor{Name: "ops"}) }()
	select {
	case err := <-shared:
		t.Fatalf("shared while alpha holds the name: %v", err)
	case <-time.After(300 * time.Millisecond): // waits for the lock of the name
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-shared; !errors.Is(err, registry.ErrNameTaken) {
		t.Fatalf("shared after alpha took the name: %v", err)
	}
}

// share is what the operator of the installation asks for in the organization of ctx.
func share(ctx context.Context, pool *pgxpool.Pool, name string, by audit.Actor) error {
	return (&registry.Store{Pool: pool}).Settings(ctx, access.ForAdmin(uuid.Nil).AsOperator().In(tenant.Org(ctx)), name,
		registry.Change{VisibleTo: registry.Optional{Set: true, Value: "installation"}}, by)
}
