package accesses

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// An access of spec 019 to an agent the default organization shares is entered in the default
// organization only: from another one it is refused, though the agent is seen there (spec 022).
func TestAccessOfSharedAgentElsewhere(t *testing.T) {
	pool := testdb.New(t)
	service := testdb.Service(t, pool)
	beta := uuid.New()
	if _, err := pool.Exec(tenant.System(context.Background(), tenant.Installation),
		`INSERT INTO organizations (id, name, slug) VALUES ($1, 'beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	def := tenant.Background()
	if _, err := registry.Apply(def, pool, registry.Agent{Name: "builder", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetShared(def, pool, "builder", true, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	try := func(ctx context.Context) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		return ownName(ctx, tx, Target{Agent: "builder", Owner: service})
	}
	if err := try(def); err != nil {
		t.Fatalf("the owner in the default organization: %v", err)
	}
	if err := try(tenant.With(context.Background(), beta)); err == nil {
		t.Fatal("an access to the shared builder from beta")
	}
}
