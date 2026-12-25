package budget_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The budget of an access holds across replicas: each counts its own requests and adds the others'
// once they synced through the base; a replica does not count its own rows twice.
func TestBudgetAcrossReplicas(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	a, b := budget.New(pool, "core-a", 3, nil), budget.New(pool, "core-b", 3, nil)
	id, other := uuid.NewString(), uuid.NewString()
	if !a.Take(tenant.DefaultOrg, id) || !a.Take(tenant.DefaultOrg, id) || !a.Take(tenant.DefaultOrg, other) {
		t.Fatal("a fresh budget refused")
	}
	for _, s := range []*budget.Budget{a, b, a} {
		if err := s.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !b.Take(tenant.DefaultOrg, id) {
		t.Fatal("b refused the third request of 3")
	}
	if b.Take(tenant.DefaultOrg, id) {
		t.Fatal("b let the fourth request of 3 through")
	}
	if !a.Take(tenant.DefaultOrg, id) {
		t.Fatal("a counted its own requests twice")
	}
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Take(tenant.DefaultOrg, id) || b.Take(tenant.DefaultOrg, id) {
		t.Fatal("the budget let more than 3 through over two replicas")
	}
	if !b.Take(tenant.DefaultOrg, other) || !b.Take(tenant.DefaultOrg, other) || b.Take(tenant.DefaultOrg, other) {
		t.Fatal("another access: 1 of a and 2 of b fill a budget of 3")
	}
}

// Two limits are taken together or not at all, and a full one is named.
func TestTakeAll(t *testing.T) {
	b := budget.New(testdb.New(t), "core", 2, nil)
	one, two, key := uuid.NewString(), uuid.NewString(), uuid.NewString()
	take := func(id string) int {
		return b.TakeAll(tenant.DefaultOrg, budget.Limit{ID: id, Times: 1}, budget.Limit{ID: key, Times: 2})
	}
	for i, c := range []struct {
		id   string
		want int
	}{{one, -1}, {one, -1}, {one, 0}, {two, -1}, {two, -1}, {uuid.NewString(), 1}} {
		if got := take(c.id); got != c.want {
			t.Errorf("call %d: %d, want %d", i, got, c.want)
		}
	}
}

// The counts of two organizations are kept each in its own.
func TestBudgetOfOrganizations(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	other := uuid.New()
	if _, err := pool.Exec(tenant.System(ctx, tenant.Installation), `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Other', 'other')`, other); err != nil {
		t.Fatal(err)
	}
	a, b := budget.New(pool, "core-a", 1, nil), budget.New(pool, "core-b", 1, nil)
	mine, theirs := uuid.NewString(), uuid.NewString()
	if !a.Take(tenant.DefaultOrg, mine) || !a.Take(other, theirs) {
		t.Fatal("a fresh budget refused")
	}
	for _, s := range []*budget.Budget{a, b} {
		if err := s.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if b.Take(tenant.DefaultOrg, mine) || b.Take(other, theirs) {
		t.Error("the other core does not see the calls")
	}
}
