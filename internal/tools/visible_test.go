package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// events records what the guard writes.
type events struct {
	mu  sync.Mutex
	all []tools.Event
}

func (e *events) ToolEvent(_ context.Context, ev tools.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, ev)
	return nil
}

func (e *events) kinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.all {
		out = append(out, ev.Kind)
	}
	return out
}

func (e *events) count(kind string) int {
	n := 0
	for _, k := range e.kinds() {
		if k == kind {
			n++
		}
	}
	return n
}

type world struct {
	pool  *pgxpool.Pool
	guard *tools.Guard
	live  *integration.Live
	ev    *events
	mask  *secret.Set
}

func checker(ctx context.Context, srv *integration.Server, h integration.HeaderFunc) ([]driver.ToolDef, error) {
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	return b.List(ctx, "")
}

// setup applies a file as the platform and builds a guard over it, as agentd does.
func setup(t *testing.T, file string, started tools.StartedStore) *world {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Background()
	// the agents of these tests are the platform's: "*" of a server is the agents of the service account
	for _, a := range []string{"a", "ticket-triage", "eval-bot", "outsider"} {
		testdb.Agent(t, pool, a, uuid.Nil)
	}
	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		integration.Env{Store: store, Check: checker}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if started == nil {
		started = tools.PGStarted{Pool: pool}
	}
	g := tools.New(tools.Config{Live: live, Store: store, Masker: mask, Started: started,
		Backends: func(srv *integration.Server, h integration.HeaderFunc) (tools.Backend, error) {
			return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
		}})
	ev := &events{}
	g.SetEvents(ev)
	return &world{pool: pool, guard: g, live: live, ev: ev, mask: mask}
}

const jiraKey = "jira-token-0123456789"

// fakeRun inserts a run the started calls can point at.
func fakeRun(t *testing.T, pool *pgxpool.Pool, id, agent string) {
	t.Helper()
	ctx := tenant.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO agents (name, team, owner_id) SELECT $1, 't', id FROM accounts WHERE subject = 'platform' ON CONFLICT DO NOTHING`, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		WITH v AS (INSERT INTO agent_versions (id, agent, version, git_sha, digest, package) VALUES (gen_random_uuid(), $2, $1::text, 'x', 'x', '{}') RETURNING id)
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT $1::uuid, v.id, $2, 's', 'c', '{}', 'model', now() FROM v`, id, agent); err != nil {
		t.Fatal(err)
	}
	openStage(t, pool, id, 1)
}

// openStage closes the stage the run is in and opens another, as an attempt does.
func openStage(t *testing.T, pool *pgxpool.Pool, run string, seq int) {
	t.Helper()
	for _, q := range []string{`UPDATE run_steps SET status = 'interrupted', finished_at = now() WHERE run_id = $1 AND status = 'running' AND $2::bigint > 0`,
		`INSERT INTO run_steps (run_id, seq, state, attempt, entry, status, started_at) OVERRIDING SYSTEM VALUE VALUES ($1, $2::bigint, 'model', $2::bigint::int, 1, 'running', now())`} {
		if _, err := pool.Exec(tenant.Background(), q, run, seq); err != nil {
			t.Fatal(err)
		}
	}
}

func registry(jira, grafana string) string {
	return `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + jira + `"}
mcp_servers:
  - name: jira
    url: ` + jira + `/mcp
    refs: [jira]
    auth: {type: header, scheme: Bearer, secret: jira-token}
    read: {jira: [get_issue, search, get_old]}
    agents: [ticket-triage, eval-bot]
  - name: grafana
    url: ` + grafana + `/mcp
    refs: [grafana]
    auth: {type: none}
    read: {grafana: [search]}
access:
  - {agent: ticket-triage, server: jira, ref: jira, functions: [create_issue], via: loop}
  - {agent: ticket-triage, server: jira, ref: jira, functions: [transition_issue], via: action}
  - {agent: ticket-triage, server: jira, ref: jira, functions: [add_comment], via: action, approval: any}
`
}

func names(l driver.ToolList) []string {
	var out []string
	for _, d := range l.Defs {
		out = append(out, d.Name)
	}
	return out
}

// Stories 1.1, 1.2, 1.4, 1.5, 1.7, 2.4 and the table of visibility of contracts/tools-port.md.
func TestVisibility(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"},
		Mutating: []string{"create_issue", "delete_issue", "transition_issue", "add_comment"}, Keys: map[string]string{"shared": jiraKey}})
	grafana := testmcp.Start(t, testmcp.Config{Name: "grafana", Read: []string{"search"}})
	w := setup(t, registry(jira.URL, grafana.URL), nil)
	ctx := tenant.Background()
	fakeRun(t, w.pool, "00000000-0000-0000-0000-000000000001", "ticket-triage")
	loop := driver.ToolScope{RunID: "00000000-0000-0000-0000-000000000001", State: "model", Entry: 1, Attempt: 1, StageSeq: 1, Agent: "ticket-triage", Scenario: "triage",
		Via: driver.ViaLoop, Declared: []string{"jira.*", "grafana.search", "jira.get_old"}}

	// the model sees read and loop access; not delete_issue, not the action functions
	l, err := w.guard.List(ctx, loop)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(l), ","); got != "grafana.search,jira.create_issue,jira.get_issue,jira.search" {
		t.Fatalf("loop sees %s", got)
	}
	// a function in read the server no longer has
	if len(l.Unavailable) != 1 || l.Unavailable[0] != (driver.ToolNote{Tool: "jira.get_old", Reason: "function gone"}) || w.ev.count(tools.EventFunctionGone) != 1 {
		t.Fatalf("unavailable %v events %v", l.Unavailable, w.ev.kinds())
	}
	// a call outside the visible never reaches the server
	if _, err := w.guard.Call(ctx, loop, "jira.delete_issue", json.RawMessage(`{}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("delete_issue: %v", err)
	}
	if _, err := w.guard.Call(ctx, loop, "jira.transition_issue", json.RawMessage(`{}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("an action function in the loop: %v", err)
	}
	if jira.Count("delete_issue")+jira.Count("transition_issue") != 0 || w.ev.count(tools.EventDenied) != 2 {
		t.Fatalf("calls %v events %v", jira.Calls(), w.ev.kinds())
	}
	// a repeat of the same refusal in the attempt writes no new event
	_, _ = w.guard.Call(ctx, loop, "jira.delete_issue", json.RawMessage(`{}`))
	if w.ev.count(tools.EventDenied) != 2 {
		t.Fatalf("a repeated refusal wrote an event: %v", w.ev.kinds())
	}
	if _, err := w.guard.Call(ctx, loop, "jira.create_issue", json.RawMessage(`{"s":"x"}`)); err != nil || jira.Count("create_issue") != 1 {
		t.Fatalf("loop access: %v %v", err, jira.Calls())
	}
	if _, err := w.guard.Call(ctx, loop, "gitlab.get_mr", nil); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("not declared: %v", err)
	}

	// in shadow the loop reads only, and the model is told why the rest is not there
	shadow := loop
	shadow.Attempt, shadow.Shadow = 2, true
	if l, err = w.guard.List(ctx, shadow); err != nil || strings.Join(names(l), ",") != "grafana.search,jira.get_issue,jira.search" ||
		!slices.Contains(l.Unavailable, driver.ToolNote{Tool: "jira.create_issue", Reason: tools.NoteShadow}) {
		t.Fatalf("shadow sees %v, notes %v, err %v", names(l), l.Unavailable, err)
	}
	if _, err := w.guard.Call(ctx, shadow, "jira.create_issue", json.RawMessage(`{"s":"y"}`)); !errors.Is(err, driver.ErrDenied) || jira.Count("create_issue") != 1 {
		t.Fatalf("a change in shadow: %v %v", err, jira.Calls())
	}

	// the action path: an access with approval: required passes Check when the scenario asks for an
	// approval, Call only with a person's approval
	act := driver.ToolScope{Agent: "ticket-triage", Scenario: "@transition/done", Via: driver.ViaAction, Declared: []string{"jira.transition_issue"}}
	if err := w.guard.Check(ctx, act, "jira.transition_issue"); !errors.Is(err, driver.ErrDenied) || !strings.Contains(err.Error(), "human approval") {
		t.Fatalf("check without an approval: %v", err)
	}
	act.ApprovalRequested = true
	if err := w.guard.Check(ctx, act, "jira.transition_issue"); err != nil {
		t.Fatalf("check with an approval to come: %v", err)
	}
	if _, err := w.guard.Call(ctx, act, "jira.transition_issue", json.RawMessage(`{}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("call approved by nobody (or a token): %v", err)
	}
	act.Approved = true
	if _, err := w.guard.Call(driver.AtMostOnce(ctx), act, "jira.transition_issue", json.RawMessage(`{}`)); err != nil || jira.Count("transition_issue") != 1 {
		t.Fatalf("call approved by a person: %v", err)
	}
	any := driver.ToolScope{Agent: "ticket-triage", Via: driver.ViaAction, Declared: []string{"jira.add_comment"}}
	if _, err := w.guard.Call(ctx, any, "jira.add_comment", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("approval any: %v", err)
	}
	// a loop access is an access of the action path too, with its approval
	if err := w.guard.Check(ctx, driver.ToolScope{Agent: "ticket-triage", Via: driver.ViaAction, ApprovalRequested: true,
		Declared: []string{"jira.create_issue"}}, "jira.create_issue"); err != nil {
		t.Fatalf("loop access on the action path: %v", err)
	}

	// eval reads only
	ev := driver.ToolScope{Agent: "ticket-triage", Scenario: "triage", Via: driver.ViaEval, Declared: []string{"jira.*"}}
	if l, _ := w.guard.List(ctx, ev); strings.Join(names(l), ",") != "jira.get_issue,jira.search" {
		t.Fatalf("eval sees %v", names(l))
	}
	// an agent the server does not let in sees nothing of it
	if l, _ := w.guard.List(ctx, driver.ToolScope{Agent: "outsider", Via: driver.ViaLoop, Declared: []string{"jira.*", "grafana.search"}}); strings.Join(names(l), ",") != "grafana.search" {
		t.Fatalf("outsider sees %v", names(l))
	}
	// a ref no server serves stops the step
	if _, err := w.guard.List(ctx, driver.ToolScope{Agent: "ticket-triage", Via: driver.ViaLoop, Declared: []string{"gitlab.get_mr"}}); !errors.Is(err, driver.ErrNotConnected) {
		t.Fatalf("not connected: %v", err)
	}
	// FR-015: one server off – the step goes on with the other
	grafana.SetMode("off")
	l, err = w.guard.List(ctx, driver.ToolScope{RunID: "00000000-0000-0000-0000-000000000002", StageSeq: 2, Agent: "eval-bot",
		Via: driver.ViaLoop, Declared: []string{"jira.get_issue", "grafana.search"}})
	if err != nil || strings.Join(names(l), ",") != "jira.get_issue" || len(l.Unavailable) != 1 || l.Unavailable[0].Reason != "server unavailable" {
		t.Fatalf("server off: %v %v %v", names(l), l.Unavailable, err)
	}
	if w.ev.count(tools.EventServerUnavailable) == 0 {
		t.Fatalf("events %v", w.ev.kinds())
	}
	// an access granted through another server than the ref leads to is no access
	if _, err := w.pool.Exec(ctx, `INSERT INTO tool_access (agent, server, ref, function, via, owner, granted_by)
		VALUES ('ticket-triage', 'grafana', 'jira', 'delete_issue', 'loop', 'ui', 'test')`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`); err != nil {
		t.Fatal(err)
	}
	if err := w.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.guard.Call(ctx, loop, "jira.delete_issue", json.RawMessage(`{}`)); !errors.Is(err, driver.ErrDenied) || w.ev.count(tools.EventAccessInvalid) == 0 {
		t.Fatalf("access through another server: %v %v", err, w.ev.kinds())
	}
}

// A key in the answer, the description and the error of a server never reaches the model unmasked.
func TestGuardMasks(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"}, Keys: map[string]string{"shared": jiraKey},
		Mode: "echo-key", Errors: map[string]string{"search": "failed"}})
	grafana := testmcp.Start(t, testmcp.Config{Read: []string{"search"}})
	w := setup(t, registry(jira.URL, grafana.URL), nil)
	ctx := tenant.Background()
	s := driver.ToolScope{Agent: "ticket-triage", Via: driver.ViaLoop, Declared: []string{"jira.get_issue", "jira.search"}}
	l, err := w.guard.List(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range l.Defs {
		if strings.Contains(d.Description, jiraKey) || !strings.Contains(d.Description, "[masked]") {
			t.Fatalf("description %q", d.Description)
		}
	}
	out, err := w.guard.Call(ctx, s, "jira.get_issue", json.RawMessage(`{}`))
	if err != nil || strings.Contains(string(out), jiraKey) || !strings.Contains(string(out), "[masked]") {
		t.Fatalf("answer %s %v", out, err)
	}
	_, err = w.guard.Call(ctx, s, "jira.search", json.RawMessage(`{}`))
	var te *driver.ToolError
	if !errors.As(err, &te) || strings.Contains(te.Text, jiraKey) || !strings.Contains(te.Text, "[masked]") {
		t.Fatalf("error %v", err)
	}
}

// FR-010: names on a gateway and on a direct server of several refs carry the ref; one ref does not.
func TestNaming(t *testing.T) {
	t.Setenv("CHARTER_SECRET_GW", "gateway-key-0123456789")
	gw := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Gateway: true,
		Refs: []string{"jira", "jira-cloud"}, Separator: "."})
	direct := testmcp.Start(t, testmcp.Config{Read: []string{"get_page"}, Refs: []string{"confluence", "wiki"}, Separator: "."})
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
mcp_servers:
  - {name: gw, url: "` + gw.URL + `/mcp", refs: "*", naming: {separator: "."}, auth: {type: none}, read: {jira: [get_issue], jira-cloud: [get_issue]}}
  - {name: docs, url: "` + direct.URL + `/mcp", refs: [confluence, wiki], naming: {separator: "."}, auth: {type: none}, read: {confluence: [get_page]}}
access:
  - {agent: a, server: gw, ref: jira, functions: [create_issue], via: loop}
  - {agent: a, server: gw, ref: jira-cloud, functions: [create_issue], via: loop}
`
	w := setup(t, file, nil)
	ctx := tenant.Background()
	s := driver.ToolScope{RunID: "00000000-0000-0000-0000-000000000003", State: "model", Entry: 1, Attempt: 1, Agent: "a", Via: driver.ViaLoop,
		Declared: []string{"jira.*", "jira-cloud.*", "confluence.get_page"}}
	l, err := w.guard.List(ctx, s)
	if err != nil || strings.Join(names(l), ",") != "confluence.get_page,jira-cloud.create_issue,jira-cloud.get_issue,jira.create_issue,jira.get_issue" {
		t.Fatalf("names %v %v", names(l), err)
	}
	fakeRun(t, w.pool, s.RunID, "a")
	for _, tool := range []string{"jira.create_issue", "jira-cloud.create_issue", "confluence.get_page"} {
		if _, err := w.guard.Call(ctx, s, tool, json.RawMessage(`{}`)); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	if gw.Count("jira.create_issue") != 1 || gw.Count("jira-cloud.create_issue") != 1 || direct.Count("confluence.get_page") != 1 {
		t.Fatalf("gateway %v direct %v", gw.Calls(), direct.Calls())
	}
	// the started calls name the function on the server: two refs, two functions
	var fns []string
	rows, _ := w.pool.Query(ctx, `SELECT server_function FROM tool_calls_started ORDER BY id`)
	for rows.Next() {
		var f string
		_ = rows.Scan(&f)
		fns = append(fns, f)
	}
	rows.Close()
	if strings.Join(fns, ",") != "jira.create_issue,jira-cloud.create_issue" {
		t.Fatalf("server functions %v", fns)
	}
	// a separator that cannot tell jira and jira-cloud apart refuses the file
	bad := strings.ReplaceAll(file, `separator: "."}, auth: {type: none}, read: {jira:`, `separator: "-"}, auth: {type: none}, read: {jira:`)
	st, _ := secret.NewStore(secret.StoreConfig{})
	_, err = integration.Apply(ctx, w.pool, []byte(bad), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{Store: st})
	var ie *integration.Error
	if !errors.As(err, &ie) || ie.Code != "invalid" || !slices.ContainsFunc(ie.Problems, func(p integration.Problem) bool {
		return strings.Contains(p.Msg, "cannot be told apart")
	}) {
		t.Fatalf("prefix clash: %v", err)
	}
}
