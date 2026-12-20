package journal_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// An owner reads the journal of the agents of the account only: the feed, the numbers, the facets,
// a run by id. The owner field is the platform's; the caches of the reader do not carry runs or
// words of other agents into the answer of an owner.
func TestJournalScope(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	alice := testdb.Account(t, s.pool, "https://idp.example", "sub-alice", "alice")
	bob := testdb.Account(t, s.pool, "https://idp.example", "sub-bob", "bob")
	// alpha is alice's, beta bob's, gamma stays with the service account; both name the result "done"
	for agent, words := range map[string]string{"alpha": "Done by alpha", "beta": "Secret of beta"} {
		pkg := `{"scenarios":{"s":{"outcomes":[{"id":"done","label":"` + words + `"}]}}}`
		if _, err := registry.Apply(ctx, s.pool, registry.Agent{Name: agent, Team: "t"}, "1.1.0", "s", []byte(pkg)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agents SET owner_id = CASE name WHEN 'alpha' THEN $1::uuid ELSE $2::uuid END
		WHERE name IN ('alpha', 'beta')`, alice, bob); err != nil {
		t.Fatal(err)
	}
	a := s.add(run{Agent: "alpha"})
	b := s.add(run{Agent: "beta"})
	s.add(run{Agent: "gamma"})
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET outcome_id = 'done' WHERE agent = 'beta'`); err != nil {
		t.Fatal(err)
	}

	// the platform reads first: the stuck runs and the words of results are cached now
	all := s.j.For(everything)
	pf, err := all.Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=7d")})
	if err != nil {
		t.Fatal(err)
	}
	if o := pf.Fields["owner"].Values; len(o) != 3 {
		t.Fatalf("owner facet of the platform: %+v", o)
	}
	// two agents name "done" in two ways: the platform sees the id
	if out := pf.Fields["outcome"].Values; len(out) != 1 || out[0].Label != nil {
		t.Fatalf("outcome facet of the platform: %+v", out)
	}
	if f, err := all.Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=7d&owner="+bob.String()), Limit: 50}); err != nil ||
		len(ids(f)) != 1 || ids(f)[0] != b {
		t.Fatalf("the platform filters by owner: %v %v", ids(f), err)
	}

	mine := s.j.For(access.ForAccount(alice))
	f, err := mine.Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=7d"), Limit: 50})
	if err != nil || len(ids(f)) != 1 || ids(f)[0] != a {
		t.Fatalf("alice's feed: %v %v", ids(f), err)
	}
	if f, err := mine.Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=7d&agent=beta"), Limit: 50}); err != nil || len(ids(f)) != 0 {
		t.Fatalf("alice filters by bob's agent: %v %v", ids(f), err)
	}
	st, err := mine.Stats(ctx, filter(t, "period=7d"))
	if err != nil || st.Window.Runs != 1 {
		t.Fatalf("alice's numbers: %+v %v", st, err)
	}
	fc, err := mine.Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=7d")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fc.Fields["owner"]; ok {
		t.Fatal("alice gets the owner facet")
	}
	var agents []string
	for _, v := range fc.Fields["agent"].Values {
		agents = append(agents, v.Value)
	}
	if !slices.Equal(agents, []string{"alpha"}) || len(fc.Fields["outcome"].Values) != 0 {
		t.Fatalf("alice's facets: agents %v, outcomes %+v", agents, fc.Fields["outcome"].Values)
	}
	// a value alice picks shows with her count and her words, not beta's
	fo, err := mine.Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=7d&outcome=done"), Fields: []string{"outcome"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := fo.Fields["outcome"].Values; len(v) != 1 || v[0].Count != 0 || v[0].Label == nil || *v[0].Label != "Done by alpha" {
		t.Fatalf("alice's picked outcome: %+v", v)
	}
	h, err := mine.Histogram(ctx, journal.HistogramRequest{Filter: filter(t, "period=7d"), Group: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range h.Buckets {
		for g := range c.By {
			if g != "alpha" {
				t.Fatalf("alice's histogram has %s", g)
			}
		}
	}
	for _, bad := range []func() error{
		func() error {
			_, err := mine.Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=7d"), Fields: []string{"owner"}})
			return err
		},
		func() error {
			_, err := mine.Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=7d&owner="+alice.String()), Limit: 50})
			return err
		},
	} {
		var br *journal.BadRequest
		if err := bad(); !errors.As(err, &br) || br.Code != "bad_filter" {
			t.Fatalf("the owner field for alice: %v", err)
		}
	}
	// by id: bob's run is not there for alice
	who := audit.Actor{Name: "alice", Account: alice}
	for name, read := range map[string]func() error{
		"detail":    func() error { _, err := mine.Detail(ctx, b, nil); return err },
		"body":      func() error { _, err := mine.Body(ctx, who, b, 1); return err },
		"context":   func() error { _, err := mine.Context(ctx, who, b, 1); return err },
		"neighbors": func() error { _, err := mine.Neighbors(ctx, b); return err },
	} {
		if err := read(); !errors.Is(err, journal.ErrNotFound) {
			t.Fatalf("alice reads the %s of bob's run: %v", name, err)
		}
	}
	if _, err := mine.Detail(ctx, a, nil); err != nil {
		t.Fatalf("alice reads her run: %v", err)
	}
	// a service token sees nothing
	if f, err := s.j.For(access.ForService("hook")).Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=7d"), Limit: 50}); err != nil || len(ids(f)) != 0 {
		t.Fatalf("a service token's feed: %v %v", ids(f), err)
	}
}
