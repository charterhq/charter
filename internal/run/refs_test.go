package run_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// refQueue stands in for the queue of script calls and keeps the arguments and the files each call got.
type refQueue struct {
	mu     sync.Mutex
	args   []string
	inputs [][]tools.ScriptInput
}

func (q *refQueue) Call(_ context.Context, _ driver.ToolScope, _ driver.ScriptFunction, args json.RawMessage, in []tools.ScriptInput) (tools.ScriptOutcome, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.args, q.inputs = append(q.args, string(args)), append(q.inputs, in)
	return tools.ScriptOutcome{Output: json.RawMessage(`{"covered": 3}`),
		Events: []tools.ScriptEvent{{Kind: tools.EventScriptCall, Data: map[string]any{"exit": 0}}}}, nil
}

func (q *refQueue) MaxArgs() int64 { return 1 << 20 }

// traceScenario reads an export through a function of a server and counts over it with a script that
// takes the export by reference (spec 017).
func traceScenario() run.Scenario {
	scn := advise
	scn.Tools = []string{"jira.get_issue", "script.trace"}
	scn.Functions = []driver.ScriptFunction{{Name: "trace", Description: "counts the coverage", Runtime: "python3", Entry: "trace.py",
		Files:       []driver.ScriptFile{{Path: "trace.py", Text: "print(1)\n"}},
		InputSchema: json.RawMessage(`{"type":"object","required":["cases"],"properties":{"cases":{"type":"string","x-charter-ref":true}}}`),
		Refs:        []string{"cases"}}}
	return scn
}

func refsRegistry(url string) string {
	return jiraRegistry(url, "  - {agent: alert-triage, server: jira, ref: jira, functions: [get_issue], via: loop}\n") +
		"scripts:\n  pools:\n    - {name: demo, agents: [alert-triage]}\n"
}

// The model reads an answer of 300 KB, gets its start with the number of the whole, and hands the number
// to the script: the script gets the answer byte for byte, the model never sees its tail; a number the
// run does not have is refused the same whatever it is, and nothing is queued.
func TestRefToScript(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, traceScenario())
	g := guardOver(t, pool, refsRegistry(jira.URL))
	q := &refQueue{}
	g.SetScripts(q)
	pad := strings.Repeat("x", 300_000) + "TAIL-MARK"
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`, `{"verdict":"y"}`},
		ToolCalls: [][]stub.ToolCall{
			{{Tool: "jira.get_issue", Args: `{"pad":"` + pad + `"}`}, {Tool: "jira.get_issue", Args: `{"k":"small"}`},
				{Tool: "script.trace", Args: `{"cases":"s1"}`}, {Tool: "script.trace", Args: `{"cases":"s2"}`},
				{Tool: "script.trace", Args: `{"cases":"s9"}`}, {Tool: "script.trace", Args: `{"cases":"s999"}`},
				{Tool: "script.trace", Args: `{"cases":"s0"}`}, {Tool: "script.trace", Args: `{"cases":"S1"}`},
				{Tool: "script.trace", Args: `{"cases":"12"}`}},
			{{Tool: "script.trace", Args: `{"cases":"s1"}`}},
		}}
	eng, _ := engineWith(t, pool, model, g)
	ctx := tenant.Background()
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q, error %q", status, runError(t, pool, id))
	}
	res := model.ToolResults[0]
	var cut string
	if json.Unmarshal([]byte(res[0]), &cut) != nil || !strings.HasSuffix(cut, "; full: s1]") || strings.Contains(cut, "TAIL-MARK") {
		t.Fatalf("the model gets the start with the number: %.200s…", res[0])
	}
	var whole struct {
		Ref    string          `json:"ref"`
		Answer json.RawMessage `json:"answer"`
	}
	if json.Unmarshal([]byte(res[1]), &whole) != nil || whole.Ref != "s2" || !strings.Contains(string(whole.Answer), "small") {
		t.Fatalf("a whole answer in an envelope: %s", res[1])
	}
	if len(q.inputs) != 2 {
		t.Fatalf("%d calls queued, want s1 and s2 only: %v", len(q.inputs), res[4:])
	}
	in := q.inputs[0][0]
	sum := sha256.Sum256(in.Text)
	if in.Name != "cases" || in.Ref != "s1" || !strings.Contains(string(in.Text), "TAIL-MARK") || hex.EncodeToString(sum[:]) != hex.EncodeToString(in.SHA256) {
		t.Fatalf("the script gets the whole answer: name %q ref %q, %d bytes", in.Name, in.Ref, len(in.Text))
	}
	var arg struct {
		Cases struct {
			Path   string `json:"path"`
			Bytes  int    `json:"bytes"`
			SHA256 string `json:"sha256"`
		} `json:"cases"`
	}
	if json.Unmarshal([]byte(q.args[0]), &arg) != nil || arg.Cases.Path != "inputs/cases" || arg.Cases.Bytes != len(in.Text) ||
		arg.Cases.SHA256 != hex.EncodeToString(in.SHA256) {
		t.Fatalf("the argument names the file: %s", q.args[0])
	}
	for i, ref := range []string{"s9", "s999", "s0", "S1", "12"} {
		if got := res[4+i]; got != "error: tool error: no such reference: "+ref {
			t.Errorf("%s: %s", ref, got)
		}
	}
	for _, req := range model.Inputs {
		if strings.Contains(string(req), "TAIL-MARK") {
			t.Fatal("the tail reached the model")
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'tool.script_denied' AND data->>'reason' = 'ref'`, id); n != 5 {
		t.Fatalf("refused references in the journal: %d", n)
	}

	// another run has an answer s1 of its own; one without any refuses s1 as made up
	other, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, other)
	if got := model.ToolResults[1][0]; got != "error: tool error: no such reference: s1" {
		t.Fatalf("s1 of another run: %s", got)
	}
}

// A new attempt of the model step keeps the numbers of the one before: the model gets the answer as it
// saw it, cut with its number, and hands the number on.
func TestRefAfterRetry(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, traceScenario())
	g := guardOver(t, pool, refsRegistry(jira.URL))
	q := &refQueue{}
	g.SetScripts(q)
	pad := strings.Repeat("x", 300_000) + "TAIL-MARK"
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.get_issue", Args: `{"pad":"` + pad + `"}`}}, {{Tool: "script.trace", Args: `{"cases":"s1"}`}}},
		Errors:    []error{errors.New("bifrost: HTTP 502: bad gateway")}}
	eng, _ := engineWith(t, pool, model, g)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q, error %q", status, runError(t, pool, id))
	}
	if len(model.Read) < 2 || len(model.Read[1]) != 1 || !strings.HasSuffix(model.Read[1][0].Text, `; full: s1]"`) ||
		strings.Contains(model.Read[1][0].Text, "TAIL-MARK") {
		t.Fatalf("the second attempt reads %v", model.Read)
	}
	if len(q.inputs) != 1 || !strings.Contains(string(q.inputs[0][0].Text), "TAIL-MARK") {
		t.Fatalf("the script after the retry: %d calls", len(q.inputs))
	}
}

// An evaluation numbers what its case reads in memory; a case does not see the numbers of another.
func TestEvaluateRefs(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"s": toolKey}})
	pool := newDB(t)
	applyAgent(t, pool, traceScenario())
	g := guardOver(t, pool, refsRegistry(jira.URL))
	q := &refQueue{}
	g.SetScripts(q)
	model := &stub.Model{Outputs: []string{`{"verdict":"x"}`},
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.get_issue", Args: `{"k":"one"}`}, {Tool: "script.trace", Args: `{"cases":"s1"}`}},
			{{Tool: "script.trace", Args: `{"cases":"s1"}`}}}}
	drv, _, _, _ := stub.Set(model)
	drv.Tools = g
	eng, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	scn := traceScenario()
	for range 2 {
		if _, err := eng.Evaluate(tenant.Background(), "alert-triage", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(q.inputs) != 1 || !strings.Contains(string(q.inputs[0][0].Text), "one") {
		t.Fatalf("the first case hands s1 on: %d calls", len(q.inputs))
	}
	if got := model.ToolResults[1][0]; got != "error: tool error: no such reference: s1" {
		t.Fatalf("s1 of another case: %s", got)
	}
}
