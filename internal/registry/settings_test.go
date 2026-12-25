package registry_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The settings of an agent: a race of two equal aliases lets one through; a new version and a transfer
// keep them; a field not given stays, an empty one clears; the change is in the audit.
func TestSettings(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	s := &registry.Store{Pool: pool}
	platform := access.ForAdmin(testdb.Service(t, pool))
	for _, name := range []string{"a-demo", "b-demo"} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: name, Team: "t"}, "1.0.0", "sha", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	by := audit.Actor{Name: "ops"}
	set := func(v string) registry.Optional { return registry.Optional{Set: true, Value: v} }

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{"a-demo", "b-demo"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.Settings(ctx, platform, name, registry.Change{Alias: set("Reviewer")}, by)
		}()
	}
	wg.Wait()
	taken := 0
	for _, err := range errs {
		if errors.Is(err, registry.ErrAliasTaken) {
			taken++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if taken != 1 {
		t.Fatalf("two agents took one alias: %v", errs)
	}
	winner := "a-demo"
	if errs[0] != nil {
		winner = "b-demo"
	}
	other := map[string]string{"a-demo": "b-demo", "b-demo": "a-demo"}[winner]
	if err := s.Settings(ctx, platform, other, registry.Change{Alias: set("REVIEWER ")}, by); !errors.Is(err, registry.ErrAliasTaken) {
		t.Fatalf("the same alias in another case: %v", err)
	}
	for _, bad := range []string{strings.Repeat("я", 41), "a\tb"} {
		if err := s.Settings(ctx, platform, other, registry.Change{Alias: set(bad)}, by); !errors.Is(err, registry.ErrInvalidAlias) {
			t.Fatalf("alias %q: %v", bad, err)
		}
	}
	if err := s.Settings(ctx, platform, other, registry.Change{Color: set("Violet")}, by); !errors.Is(err, registry.ErrInvalidColor) {
		t.Fatalf("colour Violet: %v", err)
	}
	if err := s.Settings(ctx, platform, winner, registry.Change{Color: set("violet")}, by); err != nil {
		t.Fatal(err)
	}
	// a new version and a transfer keep them
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: winner, Team: "t"}, "1.1.0", "sha", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	if err := s.Transfer(ctx, winner, alice, by); err != nil {
		t.Fatal(err)
	}
	row, err := s.Get(ctx, platform, winner)
	if err != nil || row.Alias != "Reviewer" || row.Color != "violet" {
		t.Fatalf("after a version and a transfer: %+v %v", row, err)
	}
	// the new owner clears the alias, the colour stays; someone else does not see the agent
	if err := s.Settings(ctx, access.ForAccount(alice), winner, registry.Change{Alias: set("")}, audit.Actor{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if row, _ = s.Get(ctx, platform, winner); row.Alias != "" || row.Color != "violet" {
		t.Fatalf("cleared: %+v", row)
	}
	bob := testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	if err := s.Settings(ctx, access.ForAccount(bob), winner, registry.Change{Alias: set("x")}, audit.Actor{Name: "bob"}); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("someone else: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'agent.settings' AND target = $1`, winner).Scan(&n); err != nil || n != 3 {
		t.Fatalf("audit: %d %v", n, err)
	}
}
