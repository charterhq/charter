package integration_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

var (
	platform = integration.Caller{Name: "pat", Platform: true}
	ci       = integration.Caller{Name: "ci-installation"}
)

// checker lists a server with the MCP client, as agentd does.
func checker(ctx context.Context, srv *integration.Server, h integration.HeaderFunc) ([]driver.ToolDef, error) {
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	return b.List(ctx, "")
}

func env(t *testing.T) integration.Env {
	t.Helper()
	st, err := secret.NewStore(secret.StoreConfig{})
	if err != nil {
		t.Fatal(err)
	}
	return integration.Env{Store: st, Check: checker}
}

func apply(t *testing.T, pool *pgxpool.Pool, file string, who integration.Caller, opt integration.Options) (*integration.Result, *integration.Error) {
	t.Helper()
	res, err := integration.Apply(tenant.Background(), pool, []byte(file), who, opt, env(t))
	if err == nil {
		return res, nil
	}
	var ie *integration.Error
	if !errors.As(err, &ie) {
		t.Fatalf("apply: %v", err)
	}
	return nil, ie
}

func file(url string, servers ...string) string {
	f := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + url + `"}
mcp_servers:
  - name: jira
    url: ` + url + `/mcp
    refs: [jira]
    auth: {type: header, scheme: Bearer, secret: jira-token}
    read: {jira: [get_issue, search]}
    agents: [ticket-triage]
`
	for _, s := range servers {
		f += s
	}
	return f + `access:
  - {agent: ticket-triage, server: jira, ref: jira, functions: [create_issue], via: action}
`
}

func TestParseAndCheck(t *testing.T) {
	pool := testdb.New(t)
	if _, e := apply(t, pool, file("https://jira-mcp.example.com")+"model_providers: []\n", platform, integration.Options{}); e == nil || e.Code != "unsupported" || e.Status != 422 {
		t.Fatalf("future key: %+v", e)
	}
	if _, e := apply(t, pool, strings.Repeat("#", integration.MaxFileBytes+1), platform, integration.Options{}); e == nil || e.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %+v", e)
	}
	if _, e := apply(t, pool, file("https://jira-mcp.example.com")+"extra: 1\n", platform, integration.Options{}); e == nil || e.Code != "invalid" {
		t.Fatalf("unknown key: %+v", e)
	}
	// story 5.1: a file with mistakes in the middle – every problem at once, nothing applied
	bad := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: a, ref: "env:CHARTER_DATABASE_URL", origin: "https://a.example.com"}
  - {name: b, ref: "file:./jira", origin: "https://b.example.com"}
  - {name: c, ref: "db:c", origin: "https://c.example.com"}
  - {name: gw, ref: "env:CHARTER_SECRET_GW", origin: "https://other.example.com"}
mcp_servers:
  - {name: one, url: "https://user:pw@x.example.com/mcp", refs: [jira], auth: {type: none}, call_timeout: 10m, read: {jira: ["*"]}}
  - {name: two, url: "https://y.example.com/mcp?k=v", refs: [jira], auth: {type: header, secret: gw, header: Host}, max_result_bytes: 10, list_ttl: 2h}
  - {name: gw1, url: "https://gw.example.com/mcp", refs: "*", auth: {type: agent_header, secret: gw}}
  - {name: gw2, url: "http://gw2.example.com/mcp", refs: "*", auth: {type: none}}
access:
  - {agent: x, server: one, ref: jira, functions: ["*"], via: sometimes, approval: maybe}
  - {agent: x, server: gw1, ref: jira, functions: [create], via: action}
  - {agent: y, server: one, ref: jira, functions: [create], via: action}
  - {agent: y, server: one, ref: jira, functions: [create], via: loop}
`
	_, e := apply(t, pool, bad, platform, integration.Options{})
	if e == nil || e.Code != "invalid" {
		t.Fatalf("bad file: %+v", e)
	}
	paths := map[string]bool{}
	for _, p := range e.Problems {
		paths[p.Path] = true
	}
	for _, want := range []string{"secrets[0].ref", "secrets[1].ref", "secrets[2].ref", "mcp_servers[0].url", "mcp_servers[0].call_timeout",
		"mcp_servers[0].read.jira", "mcp_servers[1].url", "mcp_servers[1].refs[0]", "mcp_servers[1].auth.header",
		"mcp_servers[1].max_result_bytes", "mcp_servers[1].list_ttl", "mcp_servers[2].auth.secret", "mcp_servers[3].refs", "mcp_servers[3].url",
		"access[0].functions", "access[0].via", "access[0].approval", "access[1].ref", "access[3].via"} {
		if !paths[want] {
			t.Errorf("no problem at %s; problems %v", want, e.Problems)
		}
	}
	var n int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM mcp_servers`).Scan(&n)
	if n != 0 {
		t.Fatalf("a refused file wrote %d servers", n)
	}
}

func TestApplyBindingsRevisions(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	const key = "jira-token-0123456789"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue", "delete_issue"},
		Keys: map[string]string{"shared": key}})
	a := file(jira.URL)

	// CI cannot bind a new reference, and it learns that before anything goes out
	if _, e := apply(t, pool, a, ci, integration.Options{DryRun: true}); e == nil || e.Code != "binding_forbidden" || e.Status != 403 {
		t.Fatalf("CI new binding: %+v", e)
	}
	if jira.Requests() != 0 {
		t.Fatalf("the server got %d requests from a refused apply", jira.Requests())
	}
	// the platform binds; the new pair is not read nor checked
	res, e := apply(t, pool, a, platform, integration.Options{})
	if e != nil || !res.Applied || res.BaseRevision != "none" || len(res.Diff.Secrets.Bound) != 1 || res.Secrets[0].Status != "unchecked" {
		t.Fatalf("first apply %+v %+v", res, e)
	}
	if jira.Requests() != 0 {
		t.Fatalf("a new binding went to the network: %d requests", jira.Requests())
	}
	revA := res.Revision
	// again: unchanged, whatever revision is passed; expect is checked
	if res, e := apply(t, pool, a, ci, integration.Options{Revision: "sha256:old"}); e != nil || !res.Unchanged || res.Applied {
		t.Fatalf("unchanged %+v %+v", res, e)
	}
	if _, e := apply(t, pool, a, ci, integration.Options{Expect: "sha256:other"}); e == nil || e.Code != "expect_mismatch" {
		t.Fatalf("expect on unchanged: %+v", e)
	}
	// a replica listed the server before: search to read had another description, create_issue too
	if _, err := pool.Exec(ctx, `INSERT INTO integration_status (kind, name, replica, status, functions, functions_hash)
		VALUES ('server', 'jira', 'host-1', 'ok', $1, 'h1')`, `[
		{"ref":"jira","name":"search","description":"search of jira, older words","read":true},
		{"ref":"jira","name":"get_issue","description":"get_issue of jira","read":true},
		{"ref":"jira","name":"create_issue","description":"create_issue, older words","read":false}]`); err != nil {
		t.Fatal(err)
	}
	// B: a dry run of CI reads the bound secret and checks the server
	b := strings.Replace(a, "functions: [create_issue]", "functions: [create_issue, delete_issue]", 1)
	dry, e := apply(t, pool, b, ci, integration.Options{DryRun: true})
	if e != nil || dry.Applied || dry.BaseRevision != revA || dry.Secrets[0].Status != "ok" || dry.Servers[0].Status != "ok" ||
		strings.Join(dry.Servers[0].Mutating, ",") != "jira.create_issue,jira.delete_issue" || len(dry.Diff.Access.Added) != 1 {
		t.Fatalf("dry run %+v %+v", dry, e)
	}
	// only a function to read whose description changed is named; a changed action is not
	if got := strings.Join(dry.Diff.ReadDescriptionsChanged, ","); got != "jira.search" {
		t.Fatalf("read descriptions changed: %q", got)
	}
	res, e = apply(t, pool, b, ci, integration.Options{Revision: dry.BaseRevision, Expect: dry.Revision})
	if e != nil || !res.Applied {
		t.Fatalf("apply B %+v %+v", res, e)
	}
	// the same request after a timeout: unchanged
	if res, e := apply(t, pool, b, ci, integration.Options{Revision: dry.BaseRevision, Expect: dry.Revision}); e != nil || !res.Unchanged {
		t.Fatalf("repeat %+v %+v", res, e)
	}
	// somebody else applied in between
	c := strings.Replace(a, "read: {jira: [get_issue, search]}", "read: {jira: [get_issue]}", 1)
	if _, e := apply(t, pool, c, platform, integration.Options{}); e != nil {
		t.Fatal(e)
	}
	if _, e := apply(t, pool, b, ci, integration.Options{Revision: dry.BaseRevision, Expect: dry.Revision}); e == nil || e.Code != "revision_mismatch" {
		t.Fatalf("stale revision: %+v", e)
	}
	// a token cannot move a secret to another origin, take over or unbind; a prune of a token needs a revision
	moved := strings.Replace(a, `origin: "`+jira.URL+`"`, `origin: "https://jira-mcp.example.com"`, 1)
	moved = strings.Replace(moved, "url: "+jira.URL+"/mcp", "url: https://jira-mcp.example.com/mcp", 1)
	for opt, code := range map[*integration.Options]string{
		{}: "origin_change_forbidden", {Takeover: true}: "takeover_forbidden", {Unbind: true}: "unbind_forbidden",
	} {
		f := a
		if code == "origin_change_forbidden" {
			f = moved
		}
		if _, e := apply(t, pool, f, ci, *opt); e == nil || e.Code != code || e.Status != 403 {
			t.Fatalf("%s: %+v", code, e)
		}
	}
	if _, e := apply(t, pool, a, ci, integration.Options{Prune: true}); e == nil || e.Code != "prune_needs_revision" {
		t.Fatalf("prune without revision: %+v", e)
	}
	// another source
	other := strings.Replace(a, "metadata: {id: prod}", "metadata: {id: staging}", 1)
	if _, e := apply(t, pool, other, platform, integration.Options{}); e == nil || e.Code != "source_mismatch" {
		t.Fatalf("source: %+v", e)
	}
	// a short value refuses the file, without the value in the answer
	t.Setenv("CHARTER_SECRET_JIRA", "short")
	if _, e := apply(t, pool, b, platform, integration.Options{}); e == nil || e.Code != "invalid" || strings.Contains(e.Error(), "short\"") {
		t.Fatalf("short value: %+v", e)
	}
	var gen int64
	var audits int
	_ = pool.QueryRow(ctx, `SELECT generation FROM integrations_state`).Scan(&gen)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'integrations.apply'`).Scan(&audits)
	if gen != 3 || audits != 3 {
		t.Fatalf("generation %d, audits %d", gen, audits)
	}
}

func TestPruneThresholds(t *testing.T) {
	pool := testdb.New(t)
	t.Setenv("CHARTER_SECRET_JIRA", "jira-token-0123456789")
	srv := func(i int) string {
		return fmt.Sprintf("  - {name: s%d, url: \"https://s%d.example.com/mcp\", refs: [r%d], auth: {type: header, secret: k%d}}\n", i, i, i, i)
	}
	sec := func(i int) string {
		return fmt.Sprintf("  - {name: k%d, ref: \"env:CHARTER_SECRET_K%d\", origin: \"https://s%d.example.com\"}\n", i, i, i)
	}
	build := func(n int) string {
		f := "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: prod}\nsecrets:\n"
		for i := range n {
			f += sec(i)
		}
		f += "mcp_servers:\n"
		for i := range n {
			f += srv(i)
		}
		return f
	}
	if _, e := apply(t, pool, build(6), platform, integration.Options{}); e != nil {
		t.Fatal(e)
	}
	// 2 servers and 2 secrets: 4 > 3
	if _, e := apply(t, pool, build(4), platform, integration.Options{}); e == nil || e.Code != "prune_required" || e.Extra["removed"] == nil {
		t.Fatalf("threshold: %+v", e)
	}
	if res, e := apply(t, pool, build(4), platform, integration.Options{Prune: true}); e != nil || len(res.Diff.Servers.Removed) != 2 {
		t.Fatalf("prune: %+v %+v", res, e)
	}
	// one of four is fine
	if res, e := apply(t, pool, build(3), platform, integration.Options{}); e != nil || len(res.Diff.Servers.Removed) != 1 {
		t.Fatalf("one removed: %+v %+v", res, e)
	}
}

// Story 3.9: a db reference in a core without CHARTER_SECRETS_KEY refuses the file and says what to set.
func TestDBRefWithoutKey(t *testing.T) {
	pool := testdb.New(t)
	f := strings.Replace(file("https://jira-mcp.example.com"), `ref: "env:CHARTER_SECRET_JIRA"`, `ref: "db:jira-token"`, 1)
	_, e := apply(t, pool, f, platform, integration.Options{DryRun: true})
	if e == nil || e.Status != 422 || len(e.Problems) != 1 || e.Problems[0].Path != "secrets[0].ref" || !strings.Contains(e.Problems[0].Msg, "set CHARTER_SECRETS_KEY") {
		t.Fatalf("db without a key: %+v", e)
	}
}
