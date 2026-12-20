package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

const readRegistry = `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "https://jira-mcp.example.com"}
mcp_servers:
  - name: jira
    url: https://jira-mcp.example.com/mcp
    refs: [jira]
    auth: {type: header, scheme: Bearer, secret: jira-token}
    read: {jira: [get_issue]}
    agents: [ticket-triage]
  - {name: wiki, url: "https://wiki-mcp.example.com/mcp", refs: [wiki], auth: {type: none}, read: {wiki: [search]}}
access:
  - {agent: ticket-triage, server: jira, ref: jira, functions: [create_issue], via: action}
`

// readEnv is the API over a registry of two servers, an agent that declares tools of one of them and the
// statuses two replicas wrote.
func readEnv(t *testing.T) env {
	t.Helper()
	base, s := setupObjects(t)
	store, _ := secret.NewStore(secret.StoreConfig{})
	s.Integrations = integration.Env{Store: store}
	ctx := tenant.Background()
	if _, err := integration.Apply(ctx, base.pool, []byte(readRegistry), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		s.Integrations); err != nil {
		t.Fatal(err)
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": {Name: "triage", Level: 2, ModelClass: "c",
		Autonomy: "act", Action: "jira.create_issue", Tools: []string{"jira.get_issue", "jira.delete_issue"},
		Approval: &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel"}}}})
	if _, err := registry.Apply(ctx, base.pool, registry.Agent{Name: "ticket-triage", Team: "sre"}, "1.4.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := base.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	fns := `[{"ref":"jira","name":"get_issue","description":"get","read":true,"read_only_hint":true},
		{"ref":"jira","name":"create_issue","description":"create","read":false,"read_only_hint":false}]`
	exec(`INSERT INTO integration_status (kind, name, replica, status, reason, functions, functions_hash, checked_at) VALUES
		('server', 'jira', 'agentd-a', 'ok', '', $1, 'sha256:aa', now() - interval '1 minute'),
		('server', 'jira', 'agentd-b', 'error', 'connection refused', NULL, NULL, now() - interval '2 minutes'),
		('server', 'wiki', 'agentd-a', 'ok', '', NULL, NULL, now() - interval '20 minutes')`, fns)
	exec(`INSERT INTO integration_status (kind, name, replica, status, fallback_agents, checked_at) VALUES
		('secret', 'jira-token', 'agentd-a', 'ok', '{ticket-triage}', now() - interval '1 minute')`)
	return base
}

// Story 4.1: two servers with their status and owner; a replica with an error is not hidden behind its
// neighbour that is ok; a check older than 10 minutes does not count.
func TestIntegrationServers(t *testing.T) {
	e := readEnv(t)
	code, out := call(t, e, http.MethodGet, "/v1/integrations/servers", "platform-token", nil)
	if code != http.StatusOK || out["source"] != "prod" || out["generation"] != float64(generation(t, e)) || !strings.HasPrefix(out["revision"].(string), "sha256:") {
		t.Fatalf("%d %v", code, out)
	}
	servers := out["servers"].([]any)
	if len(servers) != 2 {
		t.Fatalf("servers %v", servers)
	}
	jira, wiki := servers[0].(map[string]any), servers[1].(map[string]any)
	st := jira["status"].(map[string]any)
	if jira["name"] != "jira" || jira["owner"] != "file" || st["status"] != "error" || st["replica"] != "agentd-b" || st["reason"] != "connection refused" {
		t.Fatalf("jira %v", jira)
	}
	reps := jira["replicas"].([]any)
	if len(reps) != 2 || fmt.Sprint(reps[0].(map[string]any)["fallback_agents"]) != "[ticket-triage]" ||
		fmt.Sprint(reps[1].(map[string]any)["fallback_agents"]) != "[]" {
		t.Fatalf("replicas %v", reps)
	}
	if jira["functions_hash"] != "sha256:aa" || len(jira["functions"].([]any)) != 2 ||
		fmt.Sprint(jira["secrets"]) != "[map[name:jira-token reason: status:ok]]" || fmt.Sprint(jira["agents"]) != "[ticket-triage]" {
		t.Fatalf("jira details %v", jira)
	}
	if wiki["status"].(map[string]any)["status"] != "unknown" || fmt.Sprint(wiki["secrets"]) != "[]" {
		t.Fatalf("a stale check counts: %v", wiki)
	}
}

// Stories 4.2 and 4.4: the access of an agent – the missing access with the line that gives it, the
// accesses, the fallback key and a refusal of the last 7 days with its run and time (FR-040).
func TestIntegrationAccess(t *testing.T) {
	e := readEnv(t)
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO journal_events (at, kind, run_id, agent, scenario, data) VALUES
		(now() - interval '1 day', 'tool.denied', '00000000-0000-0000-0000-000000000001', 'ticket-triage', 'triage',
		 '{"function":"jira.delete_issue","server":"jira","via":"loop","reason":"no access"}'),
		(now() - interval '8 days', 'tool.denied', NULL, 'ticket-triage', 'triage', '{"function":"jira.old","reason":"no access"}'),
		(now() - interval '1 hour', 'tool.denied', NULL, 'other-agent', 'x', '{"function":"jira.x","reason":"no access"}')`); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, e, http.MethodGet, "/v1/integrations/access?agent=ticket-triage", "platform-token", nil)
	if code != http.StatusOK || out["agent"] != "ticket-triage" || out["version"] != "1.4.0" {
		t.Fatalf("%d %v", code, out)
	}
	scn := out["scenarios"].([]any)[0].(map[string]any)
	vis := scn["visible"].(map[string]any)
	if fmt.Sprint(scn["declared"]) != "[jira.create_issue jira.delete_issue jira.get_issue]" || fmt.Sprint(vis["loop"]) != "[jira.get_issue]" ||
		fmt.Sprint(vis["action"]) != "[jira.create_issue jira.get_issue]" || fmt.Sprint(scn["acts_without_approval"]) != "[]" {
		t.Fatalf("scenario %v", scn)
	}
	// read: by the registry, get_issue only reads; create_issue and delete_issue change (spec 012, T032)
	if fmt.Sprint(scn["read"]) != "[jira.get_issue]" {
		t.Fatalf("read %v", scn["read"])
	}
	missing := scn["missing"].([]any)
	if len(missing) != 1 {
		t.Fatalf("missing %v", missing)
	}
	m := missing[0].(map[string]any)
	if m["function"] != "jira.delete_issue" || m["server"] != "jira" || m["reason"] != "no access" ||
		m["hint"] != "access: {agent: ticket-triage, server: jira, ref: jira, functions: [delete_issue], via: loop}" {
		t.Fatalf("missing %v", m)
	}
	grants := out["grants"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["function"] != "create_issue" || grants[0].(map[string]any)["valid"] != true ||
		grants[0].(map[string]any)["approval"] != "required" {
		t.Fatalf("grants %v", grants)
	}
	if fmt.Sprint(out["fallback_key"]) != "[map[replicas:[agentd-a] server:jira]]" {
		t.Fatalf("fallback key %v", out["fallback_key"])
	}
	den := out["denials_7d"].([]any)
	if len(den) != 1 || den[0].(map[string]any)["function"] != "jira.delete_issue" ||
		den[0].(map[string]any)["run_id"] != "00000000-0000-0000-0000-000000000001" || den[0].(map[string]any)["at"] == "" {
		t.Fatalf("denials %v", den)
	}
	if code, _ := call(t, e, http.MethodGet, "/v1/integrations/access?agent=nobody", "platform-token", nil); code != http.StatusNotFound {
		t.Fatalf("unknown agent %d", code)
	}
	if code, _ := call(t, e, http.MethodGet, "/v1/integrations/access", "platform-token", nil); code != http.StatusBadRequest {
		t.Fatalf("no agent %d", code)
	}
}

// The tool events: only tool.*, by agent and kind, the newest first, pages by a cursor; the events of
// an evaluation have no run.
func TestIntegrationEvents(t *testing.T) {
	e := readEnv(t)
	ctx := tenant.Background()
	var b bytes.Buffer
	b.WriteString(`INSERT INTO journal_events (at, kind, run_id, agent, scenario, data) VALUES `)
	for i := range 5 {
		fmt.Fprintf(&b, `(now() - interval '%d minutes', 'tool.denied', NULL, 'ticket-triage', 'triage', '{"n":%d}'), `, i, i)
	}
	b.WriteString(`(now(), 'tool.timeout', '00000000-0000-0000-0000-000000000002', 'ticket-triage', 'triage', '{}'),
		(now(), 'usage.reconciled', NULL, 'ticket-triage', 'triage', '{}'),
		(now(), 'tool.denied', NULL, 'other-agent', 'x', '{}'),
		(now() - interval '30 days', 'tool.denied', NULL, 'ticket-triage', 'triage', '{"old":true}')`)
	if _, err := e.pool.Exec(ctx, b.String()); err != nil {
		t.Fatal(err)
	}
	var seen []any
	cursor := ""
	for range 10 {
		code, out := call(t, e, http.MethodGet, "/v1/integrations/events?agent=ticket-triage&limit=2&cursor="+cursor, "platform-token", nil)
		if code != http.StatusOK {
			t.Fatalf("%d %v", code, out)
		}
		seen = append(seen, out["events"].([]any)...)
		next, _ := out["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 6 {
		t.Fatalf("events %d: %v", len(seen), seen)
	}
	first := seen[0].(map[string]any)
	if first["kind"] != "tool.timeout" || first["run_id"] != "00000000-0000-0000-0000-000000000002" || seen[1].(map[string]any)["run_id"] != nil {
		t.Fatalf("order and runs %v", seen[:2])
	}
	for _, ev := range seen {
		if d := ev.(map[string]any)["data"].(map[string]any); d["old"] == true {
			t.Fatal("an event older than since")
		}
	}
	if code, out := call(t, e, http.MethodGet, "/v1/integrations/events?kind=tool.timeout", "platform-token", nil); code != http.StatusOK ||
		len(out["events"].([]any)) != 1 {
		t.Fatalf("kind %d %v", code, out)
	}
	if code, out := call(t, e, http.MethodGet, "/v1/integrations/events?since=2000-01-01T00:00:00Z&agent=ticket-triage", "platform-token", nil); code != http.StatusOK ||
		len(out["events"].([]any)) != 7 {
		t.Fatalf("since %d %v", code, out)
	}
	for _, q := range []string{"kind=usage.reconciled", "limit=201", "cursor=@@", "since=yesterday"} {
		if code, _ := call(t, e, http.MethodGet, "/v1/integrations/events?"+q, "platform-token", nil); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, code)
		}
	}
	var ix bool
	if err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('journal_events_tool_agent_idx') AND indisvalid)`).Scan(&ix); err != nil || !ix {
		t.Fatalf("the index of tool events: %v %v", ix, err)
	}
}

// Story 4.5: outside the platform team, 403 on the registry; the access of an agent is its owner's
// (spec 016): someone else's agent is not there.
func TestIntegrationReadsArePlatformOnly(t *testing.T) {
	e := readEnv(t)
	for _, p := range []string{"/v1/integrations/servers", "/v1/integrations/events"} {
		if code, out := call(t, e, http.MethodGet, p, "alice-token", nil); code != http.StatusForbidden || out["code"] != "forbidden" {
			t.Fatalf("%s: %d %v", p, code, out)
		}
	}
	if code, out := call(t, e, http.MethodGet, "/v1/integrations/access?agent=ticket-triage", "alice-token", nil); code != http.StatusNotFound {
		t.Fatalf("access of someone else's agent: %d %v", code, out)
	}
}

// generation is the generation of the registry now: applying the file and every new agent of the
// service account raise it.
func generation(t *testing.T, e env) int64 {
	t.Helper()
	var g int64
	if err := e.pool.QueryRow(tenant.Background(), `SELECT generation FROM integrations_state`).Scan(&g); err != nil {
		t.Fatal(err)
	}
	return g
}
