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
	if !a.Take(id) || !a.Take(id) || !a.Take(other) {
		t.Fatal("a fresh budget refused")
	}
	for _, s := range []*budget.Budget{a, b, a} {
		if err := s.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !b.Take(id) {
		t.Fatal("b refused the third request of 3")
	}
	if b.Take(id) {
		t.Fatal("b let the fourth request of 3 through")
	}
	if !a.Take(id) {
		t.Fatal("a counted its own requests twice")
	}
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Take(id) || b.Take(id) {
		t.Fatal("the budget let more than 3 through over two replicas")
	}
	if !b.Take(other) || !b.Take(other) || b.Take(other) {
		t.Fatal("another access: 1 of a and 2 of b fill a budget of 3")
	}
}
