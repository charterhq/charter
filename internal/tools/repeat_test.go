package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

func repeatRegistry(url string) string {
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
    read: {jira: [get_issue]}
    call_timeout: 1s
    max_result_bytes: 1024
access:
  - {agent: a, server: jira, ref: jira, functions: [create_issue, ghost], via: loop}
`
}

// failing is a started-call store whose writes fail.
type failing struct {
	tools.StartedStore
	start, finish bool
}

func (f failing) Start(ctx context.Context, c tools.StartedCall) (int64, error) {
	if f.start {
		return 0, errors.New("database down")
	}
	return f.StartedStore.Start(ctx, c)
}

func (f failing) Finish(ctx context.Context, id int64, outcome, result string) error {
	if f.finish {
		return errors.New("database down")
	}
	return f.StartedStore.Finish(ctx, id, outcome, result)
}

// SC-006 and stories 1.6, 1.6a, 1.6b at the guard: a done call is not repeated in a later attempt, a
// call with an unknown outcome stops the run, a call that could not be recorded is not made.
func TestRepeat(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue"}, Mutating: []string{"create_issue"},
		Keys: map[string]string{"shared": jiraKey}, Errors: map[string]string{}})
	w := setup(t, repeatRegistry(jira.URL), nil)
	ctx := tenant.Background()
	const run = "00000000-0000-0000-0000-0000000000a1"
	fakeRun(t, w.pool, run, "a")
	s := driver.ToolScope{RunID: run, State: "model", StageSeq: 1, Entry: 1, Attempt: 1, Agent: "a", Via: driver.ViaLoop,
		Declared: []string{"jira.create_issue", "jira.get_issue", "jira.ghost"}}
	call := func(s driver.ToolScope, tool, args string) (string, error) {
		out, err := w.guard.Call(ctx, s, tool, json.RawMessage(args))
		return string(out), err
	}
	// two calls with the same arguments in one attempt are both made (trigger_build twice is legal)
	if _, err := call(s, "jira.create_issue", `{"s":"x"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(s, "jira.create_issue", `{"s":"x"}`); err != nil || jira.Count("create_issue") != 2 {
		t.Fatalf("same attempt: %v %v", err, jira.Calls())
	}
	// the next attempt (the model failed with 5xx after the call): the same call gets the saved result
	s2 := s
	s2.Attempt, s2.StageSeq = 2, 2
	openStage(t, w.pool, run, 2)
	// the first attempt is over: another core has the step, and a call of it is not made
	if _, err := call(s, "jira.create_issue", `{"s":"late"}`); !errors.Is(err, driver.ErrNotSent) || jira.Count("create_issue") != 2 {
		t.Fatalf("a call under a closed stage: %v %v", err, jira.Calls())
	}
	out, err := call(s2, "jira.create_issue", `{ "s": "x" }`)
	if err != nil || !strings.Contains(out, "already done in an earlier attempt, not called again") || jira.Count("create_issue") != 2 {
		t.Fatalf("earlier attempt: %s %v %v", out, err, jira.Calls())
	}
	// other arguments are a new call: the guard does not stop a rewritten repeat (a known limit)
	if _, err := call(s2, "jira.create_issue", `{"s":"y"}`); err != nil || jira.Count("create_issue") != 3 {
		t.Fatalf("other arguments: %v %v", err, jira.Calls())
	}
	done, _ := w.guard.Done(ctx, run, "model")
	if len(done) != 3 { // the saved answer made no row
		t.Fatalf("done %d", len(done))
	}
	// a JSON-RPC error (the server has no such function) is a tool error, never an unknown outcome
	_, err = call(s2, "jira.ghost", `{}`)
	var te *driver.ToolError
	if !errors.As(err, &te) || errors.Is(err, driver.ErrOutcomeUnknown) {
		t.Fatalf("unknown tool: %v", err)
	}
	if u, _ := w.guard.Unknown(ctx, run, "model"); u != nil {
		t.Fatalf("a tool error left an unknown outcome: %+v", u)
	}

	// the answer is lost after the function ran: unknown, no second call, the next attempt sees it
	jira.SetMode("drop-after-call")
	_, err = call(s2, "jira.create_issue", `{"s":"z"}`)
	if !errors.Is(err, driver.ErrOutcomeUnknown) || jira.Count("create_issue") != 4 || w.ev.count(tools.EventOutcomeUnknown) != 1 {
		t.Fatalf("lost answer: %v %v %v", err, jira.Calls(), w.ev.kinds())
	}
	if u, _ := w.guard.Unknown(ctx, run, "model"); u == nil || u.Function != "jira.create_issue" {
		t.Fatalf("unknown %+v", u)
	}

	// a call longer than call_timeout: unknown for a function with side effects, an error for a read
	jira.SetMode("slow=3s")
	const run2 = "00000000-0000-0000-0000-0000000000a2"
	fakeRun(t, w.pool, run2, "a")
	s3 := s
	s3.RunID = run2
	if _, err := call(s3, "jira.create_issue", `{}`); !errors.Is(err, driver.ErrOutcomeUnknown) {
		t.Fatalf("timeout of a write: %v", err)
	}
	if _, err := call(s3, "jira.get_issue", `{}`); !errors.As(err, &te) || !strings.Contains(te.Text, "no answer within 1s") {
		t.Fatalf("timeout of a read: %v", err)
	}
	if w.ev.count(tools.EventTimeout) != 2 {
		t.Fatalf("events %v", w.ev.kinds())
	}
	jira.SetMode("ok")

	// a cancelled step in the middle of a call: unknown
	cctx, cancel := context.WithCancel(ctx)
	jira.SetMode("slow=500ms")
	const run3 = "00000000-0000-0000-0000-0000000000a3"
	fakeRun(t, w.pool, run3, "a")
	s4 := s
	s4.RunID = run3
	go cancel()
	if _, err := w.guard.Call(cctx, s4, "jira.create_issue", json.RawMessage(`{}`)); err == nil {
		t.Fatal("a cancelled call succeeded")
	}
	jira.SetMode("ok")
}

// A call that cannot be recorded is not made; a done call whose outcome cannot be written still
// answers the model, and the next attempt fails the run.
func TestRepeatStoreFailures(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Mutating: []string{"create_issue"}, Read: []string{"get_issue"}, Keys: map[string]string{"shared": jiraKey}})
	f := &failing{start: true}
	w := setup(t, repeatRegistry(jira.URL), f)
	f.StartedStore = tools.PGStarted{Pool: w.pool}
	ctx := tenant.Background()
	const run = "00000000-0000-0000-0000-0000000000b1"
	fakeRun(t, w.pool, run, "a")
	s := driver.ToolScope{RunID: run, State: "model", StageSeq: 1, Entry: 1, Attempt: 1, Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.create_issue"}}
	if _, err := w.guard.Call(ctx, s, "jira.create_issue", json.RawMessage(`{}`)); !errors.Is(err, driver.ErrNotSent) || jira.Count("create_issue") != 0 {
		t.Fatalf("not recorded: %v %v", err, jira.Calls())
	}
	f.start, f.finish = false, true
	if out, err := w.guard.Call(ctx, s, "jira.create_issue", json.RawMessage(`{}`)); err != nil || len(out) == 0 {
		t.Fatalf("done but not written: %s %v", out, err)
	}
	if u, _ := w.guard.Unknown(ctx, run, "model"); u == nil {
		t.Fatal("a done call whose outcome was not written must stop the next attempt")
	}
}

// The answer is masked before it is clipped: a key on the edge of the limit is never seen in part.
func TestClipAfterMask(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue"}, Keys: map[string]string{"shared": jiraKey}})
	w := setup(t, repeatRegistry(jira.URL), nil)
	s := driver.ToolScope{Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.get_issue"}}
	for shift := range 40 {
		args, _ := json.Marshal(map[string]string{"q": strings.Repeat("p", 960+shift) + jiraKey})
		out, err := w.guard.Call(tenant.Background(), s, "jira.get_issue", args)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > 1200 || strings.Contains(string(out), jiraKey[:10]) {
			t.Fatalf("shift %d: %d bytes, %s", shift, len(out), out[len(out)-80:])
		}
	}
}
