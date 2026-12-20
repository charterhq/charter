package scripts

import (
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The budget of an access holds across replicas: each counts its own requests and adds the others'
// once they synced through the base; a replica does not count its own rows twice.
func TestBudgetAcrossReplicas(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	a, b := New(pool, config.Scripts{}, nil, nil), New(pool, config.Scripts{}, nil, nil)
	a.AccessRate, b.AccessRate = 3, 3
	id, other := uuid.NewString(), uuid.NewString()
	if !a.budget().take(id) || !a.budget().take(id) || !a.budget().take(other) {
		t.Fatal("a fresh budget refused")
	}
	for _, s := range []*Service{a, b, a} {
		if err := s.syncBudget(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !b.budget().take(id) {
		t.Fatal("b refused the third request of 3")
	}
	if b.budget().take(id) {
		t.Fatal("b let the fourth request of 3 through")
	}
	if !a.budget().take(id) {
		t.Fatal("a counted its own requests twice")
	}
	if err := a.syncBudget(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.syncBudget(ctx); err != nil {
		t.Fatal(err)
	}
	if a.budget().take(id) || b.budget().take(id) {
		t.Fatal("the budget let more than 3 through over two replicas")
	}
	if !b.budget().take(other) || !b.budget().take(other) || b.budget().take(other) {
		t.Fatal("another access: 1 of a and 2 of b fill a budget of 3")
	}
}
