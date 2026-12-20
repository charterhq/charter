package integration_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

func TestPools(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	const key = "jira-token-0123456789"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"}, Keys: map[string]string{"shared": key}})
	base := file(jira.URL)
	res, e := apply(t, pool, base, platform, integration.Options{})
	if e != nil {
		t.Fatalf("base: %+v", e)
	}
	revBase := res.Revision

	withPools := base + `scripts:
  pools:
    - {name: qa, agents: [case-tracer, req-review]}
    - {name: shared, agents: "*"}
`
	res, e = apply(t, pool, withPools, platform, integration.Options{})
	if e != nil || !res.Applied || res.Revision == revBase || len(res.Pools) != 2 {
		t.Fatalf("pools: %+v %+v", res, e)
	}
	snap, err := integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.PoolsOf(access.DefaultAgent("case-tracer")); !slices.Equal(got, []string{"qa"}) {
		t.Fatalf("pools of case-tracer: %v", got)
	}
	// "*" lets in only the agents of the service account; nobody is published here
	if got := snap.PoolsOf(access.DefaultAgent("someone-else")); len(got) != 0 {
		t.Fatalf("pools of an agent of no account: %v", got)
	}
	if snap.Empty() {
		t.Fatal("a registry with pools is not empty")
	}
	if _, ok := snap.Resolve(integration.ScriptRef); ok {
		t.Fatal("ref script resolved to a server")
	}
	// a name a pool names is taken
	if has, err := snap.HasKeys(ctx, nil, "case-tracer"); err != nil || !has {
		t.Fatalf("HasKeys of a pooled agent: %v %v", has, err)
	}
	// the pool goes when the file drops it
	res, e = apply(t, pool, base, platform, integration.Options{})
	if e != nil || res.Revision != revBase {
		t.Fatalf("pools dropped: %+v %+v", res, e)
	}
	if snap, _ = integration.LoadSnapshot(ctx, pool); len(snap.Pools) != 0 {
		t.Fatalf("pools left: %v", snap.Pools)
	}
}

func TestScriptRefIsReserved(t *testing.T) {
	_ = testdb.New(t)
	f := strings.Replace(file("http://mcp.example:9"), "refs: [jira]", "refs: [jira, script]", 1)
	_, e := apply(t, testdb.New(t), f, platform, integration.Options{DryRun: true})
	if e == nil || !strings.Contains(e.Error(), "reserved") && !problemSays(e, "reserved") {
		t.Fatalf("a server with ref script: %+v", e)
	}
}

func problemSays(e *integration.Error, s string) bool {
	for _, p := range e.Problems {
		if strings.Contains(p.Msg, s) {
			return true
		}
	}
	return false
}
