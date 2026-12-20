package registry_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// Whose a name is: an account publishes its own agents and new names, the platform any agent, no
// account no existing agent; a new name the registry of integrations knows, or cannot check now, is
// refused; a name taken between the check and the write is not written over.
func TestCheckName(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, "https://idp.example.com", "alice-sub", "alice")
	bob := testdb.Account(t, pool, "https://idp.example.com", "bob-sub", "bob")
	testdb.Agent(t, pool, "a-demo", alice)
	keys := func(_ context.Context, name string) (bool, error) {
		switch name {
		case "keyed":
			return true, nil
		case "broken":
			return false, errors.New("store down")
		}
		return false, nil
	}
	for _, c := range []struct {
		name     string
		owner    uuid.UUID
		platform bool
		want     error
		exists   bool
	}{
		{"a-demo", alice, false, nil, true},
		{"a-demo", bob, false, registry.ErrNameTaken, true},
		{"a-demo", uuid.Nil, false, registry.ErrNameTaken, true},
		{"a-demo", bob, true, nil, true},
		{"fresh", bob, false, nil, false},
		{"keyed", bob, false, registry.ErrToolKey, false},
		{"keyed", bob, true, registry.ErrToolKey, false},
		{"broken", bob, false, registry.ErrToolKey, false},
	} {
		n, err := registry.CheckName(ctx, pool, c.name, c.owner, c.platform, keys)
		if !errors.Is(err, c.want) || err == nil && c.want != nil || n.Exists != c.exists {
			t.Errorf("%s by %s (platform %v): %v %+v, want %v", c.name, c.owner, c.platform, err, n, c.want)
		}
		if errors.Is(err, registry.ErrNameTaken) && n.Owner != alice {
			t.Errorf("the owner of a taken name is for the caller to keep: %+v", n)
		}
	}

	// bob publishes a version under the name alice holds: refused in the transaction, nothing written
	store := &registry.Store{Pool: pool}
	_, err := store.Publish(ctx, access.ForAccount(bob), registry.Agent{Name: "a-demo", Team: "t", OwnerID: bob}, "9.0.0", "api", "",
		[]byte(`{"scenarios":{}}`), nil, audit.Actor{Name: "bob", Account: bob})
	if !errors.Is(err, registry.ErrNameTaken) {
		t.Fatalf("a version over the agent of someone else: %v", err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM agent_versions WHERE agent = 'a-demo' AND version = '9.0.0'`).Scan(&n)
	if n != 0 {
		t.Fatal("the refused version was written")
	}
	if _, err := store.Publish(ctx, access.ForAccount(bob), registry.Agent{Name: "b-new", Team: "t", OwnerID: bob}, "1.0.0", "api", "",
		[]byte(`{"scenarios":{}}`), nil, audit.Actor{Name: "bob", Account: bob}); err != nil {
		t.Fatal(err)
	}
	var owner uuid.UUID
	_ = pool.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = 'b-new'`).Scan(&owner)
	if owner != bob {
		t.Fatalf("the owner of a new agent: %s", owner)
	}
}
