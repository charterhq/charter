package entitlement_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The sync of a replica reads every organization whatever context its loop runs in: with two
// organizations an unlabelled read is refused, and a stop set on another replica would never land.
func TestOrgsSyncOverEveryOrganization(t *testing.T) {
	pool := testdb.New(t)
	sys := tenant.System(tenant.Background(), tenant.Installation)
	o, err := entitlement.NewOrgs(sys, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	beta := uuid.New()
	if _, err := pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	if err := o.Sync(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if o.Get(beta) == nil {
		t.Fatal("beta is not in the replica")
	}
}
