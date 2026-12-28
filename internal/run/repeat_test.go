package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

const toolKey = "jira-token-0123456789"

// guardOver applies a registry file to the base and builds the guard over it, as agentd does.
func guardOver(t *testing.T, pool *pgxpool.Pool, file string) *tools.Guard {
	t.Helper()
	return guardWith(t, pool, file, secret.NewSet(nil))
}

// guardWith is guardOver with the masker of the installation.
func guardWith(t *testing.T, pool *pgxpool.Pool, file string, mask *secret.Set) *tools.Guard {
	t.Helper()
	ctx := tenant.Background()
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, srv *integration.Server, h integration.HeaderFunc) ([]driver.ToolDef, error) {
		b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
		if err != nil {
			return nil, err
		}
		defer func() { _ = b.Close() }()
		return b.List(ctx, "")
	}
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		integration.Env{Store: store, Check: check}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tools.New(tools.Config{Live: live, Store: store, Masker: mask, Started: tools.PGStarted{Pool: pool},
		Backends: func(srv *integration.Server, h integration.HeaderFunc) (tools.Backend, error) {
			return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
		}})
}

func jiraRegistry(url, access string) string {
	return `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + url + `"}
mcp_servers:
  - name: jira
    url: ` + url + `/mcp
    refs: [jira]
    auth: {type: header, scheme: Bearer, secret: jira-token}
    read: {jira: [get_issue, search]}
access:
` + access
}

// engineWith runs the engine on the stub drivers with the guard as its tools port.
func engineWith(t *testing.T, pool *pgxpool.Pool, model *stub.Model, g *tools.Guard) (*run.Engine, *stub.Channel) {
	t.Helper()
	drv, _, ch, _ := stub.Set(model)
	drv.Tools = g
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.SetEvents(eng)
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	return eng, ch
}

func toolEvents(t *testing.T, pool *pgxpool.Pool, kind string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM journal_events WHERE kind = $1`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SC-006: the model fails with 5xx after create_issue was done; the next attempt sees "already done",
// the same call gets the saved result, the server is called once and the run ends ok.
func TestRepeatAfterModelFailure(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue", "jira.get_issue"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue", Args: `{"s":"Disk full"}`}}, {{Tool: "jira.create_issue", Args: `{"s":"Disk full"}`}}},
		Errors:    []error{errors.New("bifrost: HTTP 502: bad gateway")}}
	eng, _ := engineWith(t, pool, model, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q, error %q", status, runError(t, pool, id))
	}
	if jira.Count("create_issue") != 1 {
		t.Fatalf("create_issue called %d times", jira.Count("create_issue"))
	}
	if len(model.Done) < 2 || len(model.Done[1]) != 1 || model.Done[1][0].Tool != "jira.create_issue" ||
		!strings.Contains(model.ToolResults[1][0], "already done in an earlier attempt") {
		t.Fatalf("done %v results %v", model.Done, model.ToolResults)
	}
	if n := count(t, pool, `SELECT count(*) FROM tool_calls_started WHERE run_id = $1`, id); n != 0 {
		t.Fatalf("started calls left after the run: %d", n)
	}
}

// A run in shadow changes nothing: a function with side effects the model calls in its step by via: loop
// is refused, the functions to read go through. The same agent live calls both.
func TestShadowLoopChangesNothing(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue", "jira.get_issue"}
	applyPackage(t, pool, "1.0.0", run.Package{Scenarios: map[string]run.Scenario{"triage": scn}, Connections: map[string]run.Connection{
		"shadow": {Name: "shadow", Scenarios: []string{"triage"}, Status: run.ConnShadow, Channels: map[string]string{"shadow": "chan-shadow"}},
		"live":   {Name: "live", Scenarios: []string{"triage"}, Status: run.ConnActive},
	}})
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	calls := []stub.ToolCall{{Tool: "jira.create_issue", Args: `{"s":"Disk full"}`}, {Tool: "jira.get_issue", Args: `{}`}}
	eng, _ := engineWith(t, pool, &stub.Model{Outputs: []string{`{"verdict":"x"}`, `{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{calls, calls}}, g)
	shadowRun := ""
	for i, conn := range []string{"shadow", "live"} {
		env := envelope("d-"+conn, "fp-"+conn)
		env.Connection = conn
		id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
		if err != nil {
			t.Fatal(err)
		}
		if conn == "shadow" {
			shadowRun = id
		}
		waitDone(t, pool, id)
		if jira.Count("create_issue") != i || jira.Count("get_issue") != i+1 {
			t.Fatalf("%s: create_issue %d, get_issue %d", conn, jira.Count("create_issue"), jira.Count("get_issue"))
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE kind = 'tool.denied' AND run_id = $1 AND data ->> 'reason' = 'shadow'`, shadowRun); n != 1 {
		t.Fatalf("%d refusals in the journal say shadow", n)
	}
}

// Story 1.6: the answer of create_issue is lost: the run fails at once, the server is called once, the
// journal has tool.outcome_unknown.
func TestOutcomeUnknownFailsRun(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey},
		Mode: "drop-after-call"})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue"}}, {{Tool: "jira.create_issue"}}}}
	eng, _ := engineWith(t, pool, model, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "tool call outcome unknown, check by hand: jira.create_issue") {
		t.Fatalf("error %q", e)
	}
	if jira.Count("create_issue") != 1 || model.CallCount() != 1 || toolEvents(t, pool, "tool.outcome_unknown") != 1 {
		t.Fatalf("calls %d, model %d, events %d", jira.Count("create_issue"), model.CallCount(), toolEvents(t, pool, "tool.outcome_unknown"))
	}
}

// Story 1.5b: a draft approved by a token does not satisfy approval: required; a person's does. Story
// 1.5a: an act scenario without an approval is refused in Checking, before a draft.
func TestApprovalKind(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, act)
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action}\n"))
	eng, ch := engineWith(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, g)
	ctx := tenant.Background()
	for i, who := range []string{"token", "person"} {
		id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d"+who, "fp"+who))
		waitFor(t, "approval", func() bool { r, ok := ch.LastApproval(); return ok && r.RunID == id })
		r, _ := ch.LastApproval()
		resolve := eng.ResolveAsSystem
		if who == "person" {
			resolve = func(ctx context.Context, waitID, by, fingerprint string, approve bool) error {
				return eng.Resolve(ctx, waitID, driver.Person{ID: by, Login: by}, fingerprint, approve)
			}
		}
		if err := resolve(ctx, r.WaitID, "lead", r.Fingerprint, true); err != nil {
			t.Fatal(err)
		}
		status := waitDone(t, pool, id)
		if who == "token" && (status != run.StatusFailed || !strings.Contains(runError(t, pool, id), "not done: the access needs a human approval")) {
			t.Fatalf("token: %s %q", status, runError(t, pool, id))
		}
		if who == "person" && status != run.StatusOK {
			t.Fatalf("person: %s %q", status, runError(t, pool, id))
		}
		if jira.Count("create_issue") != i {
			t.Fatalf("%s: calls %d", who, jira.Count("create_issue"))
		}
	}
	if toolEvents(t, pool, "tool.denied") != 1 {
		t.Fatalf("denied events %d", toolEvents(t, pool, "tool.denied"))
	}
}

func TestCheckingRefuses(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action}\n"))
	eng, _ := engineWith(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed || !strings.Contains(runError(t, pool, id), "human approval") {
		t.Fatalf("status %s %q", status, runError(t, pool, id))
	}
	if n := count(t, pool, `SELECT count(*) FROM drafts WHERE run_id = $1`, id); n != 0 || jira.Count("create_issue") != 0 {
		t.Fatalf("drafts %d, calls %d", n, jira.Count("create_issue"))
	}
}

// FR-016, story 1.7: an evaluation sees the functions to read only; FR-014: its events have no run and
// are written every time.
func TestEvalReadsOnly(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, advise) // the platform's agent: "*" of the server lets it in
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue"}, {Tool: "jira.create_issue"}}}}
	eng, _ := engineWith(t, pool, model, g)
	scn := advise
	scn.Tools = []string{"jira.*"}
	if _, err := eng.Evaluate(tenant.Background(), "alert-triage", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(model.Defs[0], ",") != "jira.get_issue,jira.search" || jira.Count("create_issue") != 0 {
		t.Fatalf("eval sees %v, calls %v", model.Defs, jira.Calls())
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE kind = 'tool.denied' AND run_id IS NULL AND agent = $1`, "alert-triage"); n != 2 {
		t.Fatalf("eval denials %d, want 2", n)
	}
}

// Story 1.3: the action of a transition is in the tools of no scenario. With the access the command
// starts the run; without it, or without the key of the server, the command is refused before a run
// (NotReadyError, 409 not_ready in the API) and the server gets nothing.
func TestTransitionActionAccess(t *testing.T) {
	const action = "jira.create_issue"
	cases := []struct {
		name, key, access, problem string
	}{
		{"access", toolKey, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action}\n", ""},
		{"no access", toolKey, "  - {agent: other-agent, server: jira, ref: jira, functions: [create_issue], via: action}\n", "no access to " + action},
		{"no key", "", "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action}\n", "no key for jira"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CHARTER_SECRET_JIRA", c.key)
			jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey}})
			pool := newDB(t)
			p := transitionPackage()
			p.Object.Transitions[0].Action = action
			scn := p.Scenarios[run.TransitionPrefix+"review"]
			scn.Action = action
			p.Scenarios[run.TransitionPrefix+"review"] = scn
			for name, s := range p.Scenarios {
				if slices.Contains(s.Tools, action) {
					t.Fatalf("scenario %s lists the action in its tools", name)
				}
			}
			applyPackage(t, pool, "1.0.0", p)
			g := guardOver(t, pool, jiraRegistry(jira.URL, c.access))
			eng, _ := engineWith(t, pool, &stub.Model{}, g)
			ctx := tenant.Background()
			obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
			if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}}, as("alice")); err != nil {
				t.Fatal(err)
			}
			v := fill(t, eng, obj.ID, 0)
			runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
			if c.problem == "" {
				if err != nil || runID == "" {
					t.Fatalf("with the access: %q %v", runID, err)
				}
				return
			}
			var notReady *run.NotReadyError
			if !errors.As(err, &notReady) || len(notReady.Problems) != 1 || notReady.Problems[0] != c.problem {
				t.Fatalf("want %q, got %v", c.problem, err)
			}
			if n := count(t, pool, `SELECT count(*) FROM runs WHERE scenario = $1`, run.TransitionPrefix+"review"); n != 0 || jira.Count("create_issue") != 0 {
				t.Fatalf("runs %d, calls %d after a refused command", n, jira.Count("create_issue"))
			}
		})
	}
}

// Story 3.7: a stop comes while a writing tool call of the model step hangs: the call is cut, its
// outcome is unknown in the journal, and the notice of the stop names it to be checked by hand.
func TestCancelCutsAWritingToolCall(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": toolKey},
		Mode: "slow=2m"})
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.create_issue"}
	applyAgent(t, pool, scn)
	g := guardOver(t, pool, jiraRegistry(jira.URL, "  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: loop}\n"))
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`}, ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue", Args: `{"s":"Disk full"}`}}}}
	eng, ch := engineWith(t, pool, model, g)
	ctx := tenant.Background()
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("w1", "fp-w1"))
	waitFor(t, "the writing call", func() bool {
		return count(t, pool, `SELECT count(*) FROM tool_calls_started WHERE run_id = $1`, id) == 1
	})
	start := time.Now()
	if _, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "wrong project"); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusCancelled || time.Since(start) > 10*time.Second {
		t.Fatalf("status %q after %s", status, time.Since(start))
	}
	if n := toolEvents(t, pool, "tool.outcome_unknown"); n != 1 {
		t.Fatalf("outcome_unknown events %d", n)
	}
	if p, ok := ch.LastPost(); !ok || !strings.Contains(p.Text, "Call jira.create_issue may have run, check by hand.") {
		t.Fatalf("notice %+v", p)
	}
	// what may have been made is not made again: the same delivery starts nothing, the same event given anew is a repeat
	if again, dup, err := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("w1", "fp-w1")); err != nil || !dup || again != id {
		t.Fatalf("the delivery after the stop: run %s, duplicate %v, %v", again, dup, err)
	}
	anew, _, err := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("w2", "fp-w1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, anew); status != run.StatusSkipped {
		t.Fatalf("the event given anew after the stop: %q", status)
	}
	if n := model.CallCount(); n != 1 {
		t.Fatalf("the model was asked %d times: it could make the change again", n)
	}
}

// A call that never left is no change: the stopped event may start again.
func TestCancelAfterACallNotSent(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	eng, _, _ := cancelEngine(t, pool, model, testConfig())
	ctx := tenant.Background()
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("n1", "fp-n1"))
	waitFor(t, "model call", func() bool { return model.CallCount() == 1 })
	if _, err := pool.Exec(ctx, `INSERT INTO tool_calls_started (run_id, state, entry, attempt, server, server_function, function, args_fp, args, outcome)
		VALUES ($1, 'model', 1, -1, 'jira', 'create_issue', 'jira.create_issue', 'fp', '{}', 'not_sent')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Cancel(ctx, uuid.MustParse(id), "platform-lead", "wrong"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	if id2, dup, err := eng.Accept(ctx, "alert-triage", "triage", stopEnvelope("n1", "fp-n1")); err != nil || dup || id2 == id {
		t.Fatalf("the event after the stop: run %s, duplicate %v, %v", id2, dup, err)
	}
}
