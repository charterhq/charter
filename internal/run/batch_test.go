package run_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// ConnectionStatesFor answers as ConnectionStates does for each agent – granted, ungranted, past the
// surface of its grant, without a version – and its queries do not grow with the number of agents.
func TestConnectionStatesFor(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	apply := func(name, version string, p run.Package, grant bool) {
		t.Helper()
		b, _ := json.Marshal(p)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: name, Team: "sre"}, version, "sha-"+version, "", b,
			registry.Origin{Grant: grant}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	past := func(p *run.Package) {
		s := p.Scenarios["triage"]
		s.Action = "jira.delete_issue"
		p.Scenarios["triage"] = s
	}
	var plain, all []string
	for k := range 50 {
		name := fmt.Sprintf("a-%02d", k)
		all = append(all, name)
		switch k % 4 {
		case 0: // granted live
			apply(name, "1.0.0", sre(act, run.ConnActive, nil), true)
			plain = append(plain, name)
		case 1: // granted, then a version past the surface waits
			apply(name, "1.0.0", sre(act, run.ConnActive, nil), true)
			apply(name, "1.1.0", sre(act, run.ConnActive, past), false)
		case 2: // published by its owner: no grant
			apply(name, "1.0.0", sre(act, run.ConnShadow, nil), false)
			plain = append(plain, name)
		case 3: // no version at all
			testdb.Agent(t, pool, name, testdb.Service(t, pool))
		}
	}

	got, err := run.ConnectionStatesFor(ctx, pool, all)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range all {
		want, err := run.ConnectionStates(ctx, pool, name)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[name], want) {
			t.Errorf("%s: batch %+v, one by one %+v", name, got[name], want)
		}
	}
	if s := got["a-01"]; len(s) != 1 || s[0].Version != "1.0.0" || len(s[0].Pending) == 0 {
		t.Errorf("past the surface: %+v", s)
	}

	// the number of queries: one agent and all the plain ones alike, each on packages not decoded yet
	var c testdb.Counter
	counted := testdb.Counted(t, pool, &c)
	fresh := func(prefix string, n int) []string {
		var names []string
		for k := range n {
			name := fmt.Sprintf("%s-%02d", prefix, k)
			apply(name, "1.0.0", sre(act, run.ConnActive, nil), true)
			names = append(names, name)
		}
		return names
	}
	one, many := fresh("one", 1), fresh("many", 50)
	if _, err := counted.Exec(ctx, `SELECT 1`); err != nil { // the label of the connection goes first
		t.Fatal(err)
	}
	mark := c.N()
	if _, err := run.ConnectionStatesFor(ctx, counted, one); err != nil {
		t.Fatal(err)
	}
	n1 := c.Since(mark)
	mark = c.N()
	if _, err := run.ConnectionStatesFor(ctx, counted, append(many, plain...)); err != nil {
		t.Fatal(err)
	}
	if n50 := c.Since(mark); n50 != n1 {
		t.Errorf("queries: %d for one agent, %d for %d", n1, n50, len(many)+len(plain))
	}
}
