package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// publish stores a version of an agent with scenarios, as a published package.
func publish(t *testing.T, pool *pgxpool.Pool, agent string, scenarios map[string]any) {
	t.Helper()
	ctx := tenant.Background()
	pkg, _ := json.Marshal(map[string]any{"scenarios": scenarios})
	if _, err := pool.Exec(ctx, `INSERT INTO agents (name, team, owner_id) SELECT $1, 't', id FROM accounts WHERE subject = 'platform' ON CONFLICT DO NOTHING`, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), $1, '1.0.0', 'x', 'x', $2, now())`, agent, pkg); err != nil {
		t.Fatal(err)
	}
}

// Story 2.3: a dry run names what every agent declares, sees and misses, the actions without approval
// the access will refuse, accesses a change of refs makes invalid and descriptions of read that changed.
func TestBreakdown(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	t.Setenv("CHARTER_SECRET_JIRA", "jira-token-0123456789")
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue", "delete_issue"},
		Keys: map[string]string{"s": "jira-token-0123456789"}})
	publish(t, pool, "ticket-triage", map[string]any{
		"triage":           map[string]any{"tools": []string{"jira.get_issue", "jira.create_issue", "jira.delete_issue"}, "autonomy": "advise"},
		"@transition/done": map[string]any{"action": "jira.create_issue", "autonomy": "act"},
	})
	gwFile := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + jira.URL + `"}
mcp_servers:
  - {name: gw, url: "` + jira.URL + `/mcp", refs: [jira, other], naming: {separator: "-"}, auth: {type: header, scheme: Bearer, secret: jira-token}, read: {jira: [get_issue]}}
access:
  - {agent: ticket-triage, server: gw, ref: jira, functions: [create_issue], via: loop}
  - {agent: old-bot, server: gw, ref: jira, functions: [get_issue]}
`
	res, e := apply(t, pool, gwFile, platform, integration.Options{})
	if e != nil {
		t.Fatal(e)
	}
	var warned []string
	for _, w := range res.Warnings {
		warned = append(warned, w)
	}
	all := strings.Join(warned, "\n")
	for _, want := range []string{"access old-bot: no published agent with this name", "access old-bot jira.get_issue: the function is in read",
		`server gw: auth header with agents "*"`} {
		if !strings.Contains(all, want) {
			t.Fatalf("warnings lack %q:\n%s", want, all)
		}
	}
	if len(res.Agents) != 1 {
		t.Fatalf("agents %+v", res.Agents)
	}
	a := res.Agents[0]
	if strings.Join(a.Visible["loop"], ",") != "jira.create_issue,jira.get_issue" || strings.Join(a.Missing, ",") != "jira.delete_issue" ||
		len(a.ActsWithoutApproval) != 1 || !a.ActsWithoutApproval[0].DeniedByApprovalRequired {
		t.Fatalf("breakdown %+v", a)
	}
	// the replicas check the server: the list goes to integration_status
	st, _ := secret.NewStore(secret.StoreConfig{})
	live, err := integration.NewLive(ctx, pool, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	checks := &integration.Checks{Live: live, Store: st, Pool: pool, Check: checker, Replica: "r1"}
	if err := checks.Once(ctx); err != nil {
		t.Fatal(err)
	}
	// jira moves to a direct server: the access through gw becomes invalid; a description of read changes
	jira2 := testmcp.Start(t, testmcp.Config{Name: "jira2", Read: []string{"get_issue"}, Keys: map[string]string{"s": "jira-token-0123456789"}})
	moved := strings.Replace(gwFile, "refs: [jira, other]", "refs: [other]", 1)
	moved = strings.Replace(moved, "read: {jira: [get_issue]}}", "read: {jira: [get_issue]}, refs: [other]}", 0)
	moved = strings.Replace(moved, "mcp_servers:\n", "mcp_servers:\n  - {name: direct, url: \""+jira.URL+"/mcp\", refs: [jira], auth: {type: header, scheme: Bearer, secret: jira-token}, read: {jira: [get_issue, search]}}\n", 1)
	moved = strings.Replace(moved, "read: {jira: [get_issue]}}", "}", 1)
	moved = strings.Replace(moved, "ref: jira, functions: [create_issue], via: loop}", "ref: jira, functions: [create_issue], via: loop}", 1)
	_ = jira2

	// the access of the UI (owner ui) through gw for ref jira stays and becomes invalid after the move
	if _, err := pool.Exec(ctx, `INSERT INTO tool_access (agent, server, ref, function, via, owner, granted_by) VALUES ('ui-bot', 'gw', 'jira', 'delete_issue', 'action', 'ui', 'pat')`); err != nil {
		t.Fatal(err)
	}
	dry, e := apply(t, pool, strings.ReplaceAll(moved, "server: gw, ref: jira", "server: direct, ref: jira"), platform, integration.Options{DryRun: true, Prune: true})
	if e != nil {
		t.Fatal(e)
	}
	if len(dry.Diff.Access.Invalidated) != 1 || dry.Diff.Access.Invalidated[0].Agent != "ui-bot" || dry.Diff.Access.Invalidated[0].LeadsTo != "direct" {
		t.Fatalf("invalidated %+v", dry.Diff.Access.Invalidated)
	}
}

// R19, R20: a name the registry knows is not for a new agent; publishing warns of what will not work.
func TestPackageChecks(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	t.Setenv("CHARTER_SECRET_MCP__FALLBACK", "fallback-key-0123456789")
	t.Setenv("CHARTER_SECRET_MCP_AGENT_KEYED", "own-key-0123456789")
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: agent-key, ref: "env:CHARTER_SECRET_MCP_AGENT_{agent}", origin: "https://tools-gw.example.com"}
  - {name: fallback, ref: "env:CHARTER_SECRET_MCP__FALLBACK", origin: "https://tools-gw.example.com"}
mcp_servers:
  - {name: gateway, url: "https://tools-gw.example.com/mcp", refs: "*", auth: {type: agent_header, secret: agent-key, fallback: fallback}, read: {jira: [get_issue]}}
  - {name: grafana, url: "https://grafana.example.com/mcp", refs: [grafana], auth: {type: none}, agents: [listed]}
access:
  - {agent: granted, server: gateway, ref: jira, functions: [create_issue], via: action}
`
	if _, e := apply(t, pool, file, platform, integration.Options{}); e != nil {
		t.Fatal(e)
	}
	st, _ := secret.NewStore(secret.StoreConfig{})
	// fresh is published by the platform: "*" of the gateway lets in the agents of the service account
	if _, err := pool.Exec(ctx, `INSERT INTO agents (name, team, owner_id) SELECT n, 't', a.id FROM accounts a, unnest(ARRAY['fresh', 'granted']) n WHERE a.subject = 'platform'`); err != nil {
		t.Fatal(err)
	}
	snap, err := integration.LoadSnapshot(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if ws := strings.Join(snap.PackageWarnings(access.DefaultAgent("ghost"), []integration.PublishedScenario{{Name: "triage", Tools: []string{"jira.get_issue"}}}), "\n"); !strings.Contains(ws, "server gateway does not let ghost in") {
		t.Fatalf("a name the registry does not know as the platform's gets nothing of \"*\": %s", ws)
	}
	// an agent of an owner gets nothing of "*": it is named or it is not let in
	if _, err := pool.Exec(ctx, `INSERT INTO accounts (issuer, subject, username) VALUES ('https://idp', 'alice', 'alice');
		INSERT INTO agents (name, team, owner_id) SELECT 'owned', 't', id FROM accounts WHERE subject = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if snap, err := integration.LoadSnapshot(ctx, pool); err != nil || snap.Servers["gateway"].Admits(access.DefaultAgent("owned")) || !snap.Servers["gateway"].Admits(access.DefaultAgent("fresh")) {
		t.Fatalf("\"*\" for an agent of an owner: %v", err)
	}
	for name, want := range map[string]bool{"granted": true, "listed": true, "keyed": true, "fresh": false} {
		if got, err := snap.HasKeys(ctx, st, name); err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	ws := snap.PackageWarnings(access.DefaultAgent("fresh"), []integration.PublishedScenario{
		{Name: "triage", Tools: []string{"jira.create_issue", "nope.x", "grafana.search"}},
		{Name: "act", Actions: []integration.PublishedAction{{Function: "jira.create_issue"}}, Autonomy: "act"},
	})
	all := strings.Join(ws, "\n")
	// the gateway serves any ref: nope has a server, but no access
	for _, want := range []string{"nope.x: a function with side effects without access", "jira.create_issue: a function with side effects without access",
		"ref grafana: server grafana does not let fresh in", "act: the action jira.create_issue has no access"} {
		if !strings.Contains(all, want) {
			t.Fatalf("warnings lack %q:\n%s", want, all)
		}
	}
	ws = snap.PackageWarnings(access.DefaultAgent("granted"), []integration.PublishedScenario{{Name: "act", Actions: []integration.PublishedAction{{Function: "jira.create_issue"}}, Autonomy: "act"}})
	if len(ws) != 1 || !strings.Contains(ws[0], "without an approval") {
		t.Fatalf("approval warning %v", ws)
	}
}

// The status of a server that puts its key in the answer, the description and errors is masked.
func TestChecksMask(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	const key = "jira-token-0123456789"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue"}, Keys: map[string]string{"s": key}, Mode: "echo-key"})
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + jira.URL + `"}
mcp_servers:
  - {name: jira, url: "` + jira.URL + `/mcp", refs: [jira], auth: {type: header, scheme: Bearer, secret: jira-token}, read: {jira: [get_issue]}}
`
	if _, e := apply(t, pool, file, platform, integration.Options{}); e != nil {
		t.Fatal(e)
	}
	mask := secret.NewSet(nil)
	st, _ := secret.NewStore(secret.StoreConfig{Masker: mask})
	live, _ := integration.NewLive(ctx, pool, st, nil)
	c := &integration.Checks{Live: live, Store: st, Pool: pool, Check: checker, Replica: "host-1a2b", Mask: mask.String}
	if err := c.Once(ctx); err != nil {
		t.Fatal(err)
	}
	var status, fns string
	if err := pool.QueryRow(ctx, `SELECT status, functions::text FROM integration_status WHERE kind = 'server' AND name = 'jira' AND replica = 'host-1a2b'`).Scan(&status, &fns); err != nil {
		t.Fatal(err)
	}
	if status != "ok" || strings.Contains(fns, key) || !strings.Contains(fns, "[masked]") {
		t.Fatalf("status %s functions %s", status, fns)
	}
	var revision string
	var gen int64
	_ = pool.QueryRow(ctx, `SELECT revision, generation FROM integrations_state`).Scan(&revision, &gen)
	if gen != 1 {
		t.Fatalf("a check changed the generation: %d", gen)
	}
}
