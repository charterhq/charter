package run_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// subStep is a row under a stage, with the stage it belongs to.
type subStep struct {
	Kind, Status, Name, Error, State   string
	Parent, ParentEntry, ParentAttempt int
	ParentStatus                       string
}

func (s subStep) String() string {
	out := s.Kind + ":" + s.Status
	if s.Name != "" {
		out += ":" + s.Name
	}
	return out
}

func subSteps(t *testing.T, pool *pgxpool.Pool, id string) []subStep {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `
		SELECT s.kind, s.status, s.name, s.error, s.state, p.seq, p.entry, p.attempt, p.status
		FROM run_steps s JOIN run_steps p ON p.run_id = s.run_id AND p.seq = s.parent_seq
		WHERE s.run_id = $1 AND s.kind <> 'stage' ORDER BY s.seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []subStep
	for rows.Next() {
		var s subStep
		if err := rows.Scan(&s.Kind, &s.Status, &s.Name, &s.Error, &s.State, &s.Parent, &s.ParentEntry, &s.ParentAttempt, &s.ParentStatus); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func kinds(steps []subStep) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.String())
	}
	return strings.Join(out, " ")
}

func call(n string, u driver.Usage, errText string) []driver.StepEvent {
	return []driver.StepEvent{{Kind: driver.ModelCallStarted, ID: "m" + n},
		{Kind: driver.ModelCallEnded, ID: "m" + n, Error: errText, Call: &driver.ModelCall{Usage: u}}}
}

func tool(n, name, errText string) []driver.StepEvent {
	return []driver.StepEvent{{Kind: driver.ToolCalled, ID: "t" + n, Tool: name, Input: json.RawMessage(`{}`)},
		{Kind: driver.ToolAnswered, ID: "t" + n, Tool: name, Error: errText}}
}

func cat(evs ...[]driver.StepEvent) []driver.StepEvent {
	var out []driver.StepEvent
	for _, e := range evs {
		out = append(out, e...)
	}
	return out
}

// History 2, scenario 2: the failed attempt of the model and its repeat are two subtrees, each with
// its own steps; the calls of both are in the usage of the run.
func TestStepsOfRepeatedAttempt(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	u := driver.Usage{InputTokens: 10, OutputTokens: 2, Cost: 0.5, Model: "m", Provider: "p", FinishReason: "stop"}
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`},
		Steps: [][]driver.StepEvent{
			cat(call("1", u, ""), tool("1", "metrics.query", ""), tool("2", "logs.search", "timeout"), call("2", u, "gateway down")),
			cat(call("3", u, ""), tool("3", "metrics.query", "")),
		},
		Errors: []error{errors.New("gateway down")}}
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, _, _ := startWithConfig(t, pool, model, cfg)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	steps := subSteps(t, pool, id)
	var first, second []subStep
	for _, s := range steps {
		switch {
		case s.State != "model":
		case s.ParentStatus == "failed":
			first = append(first, s)
		case s.ParentStatus == "ok":
			second = append(second, s)
		}
	}
	if got := kinds(first); got != "model_call:ok tool_call:ok:metrics.query tool_call:failed:logs.search model_call:failed" {
		t.Fatalf("failed attempt: %s", got)
	}
	if got := kinds(second); got != "model_call:ok tool_call:ok:metrics.query" {
		t.Fatalf("repeated attempt: %s", got)
	}
	if first[0].Parent == second[0].Parent || first[0].ParentEntry != second[0].ParentEntry {
		t.Fatalf("one subtree, or two entries: %+v %+v", first[0], second[0])
	}
	if first[2].Error != "timeout" || first[3].Error != "gateway down" {
		t.Fatalf("errors of steps %q %q", first[2].Error, first[3].Error)
	}
	var cost float64
	var in int64
	if err := pool.QueryRow(tenant.Background(), `SELECT cost, tokens_in FROM runs WHERE id = $1`, id).Scan(&cost, &in); err != nil {
		t.Fatal(err)
	}
	// the cost is the three calls; the tokens are what the stub reports for each attempt (100), beyond
	// the calls it told of
	if cost != 1.5 || in != 200 {
		t.Fatalf("usage of the run: cost %v, tokens in %d", cost, in)
	}
}

// Events that do not pair: an end without a start is recorded closed with its usage, a start
// without an end is interrupted when the stage ends. Reasoning is no step.
func TestUnpairedEvents(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	u := driver.Usage{InputTokens: 7, OutputTokens: 1, Cost: 0.25}
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{{
		{Kind: driver.ModelReasoned, ID: "r1", Text: "thinking"},
		{Kind: driver.ModelCallEnded, ID: "lonely", Call: &driver.ModelCall{Usage: u}},
		{Kind: driver.ToolCalled, ID: "open", Tool: "metrics.query"},
		{Kind: driver.ToolAnswered, ID: "late", Tool: "logs.search"},
	}}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	steps := subSteps(t, pool, id)
	if got := kinds(steps); got != "model_call:ok tool_call:interrupted:metrics.query tool_call:ok:logs.search delivery:ok:chat message:ok:main" {
		t.Fatalf("steps %s", got)
	}
	var cost float64
	_ = pool.QueryRow(tenant.Background(), `SELECT cost FROM runs WHERE id = $1`, id).Scan(&cost)
	if cost != 0.25 {
		t.Fatalf("cost of the run %v", cost)
	}
}

// The action is a step with the function of the tool; the delivery of the answer is a step, the
// approval request and the failure notice are not.
func TestActionAndDeliverySteps(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ok, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	waitDone(t, pool, ok)
	if got := kinds(subSteps(t, pool, ok)); got != "model_call:ok action:ok:jira.create_issue delivery:ok:chat message:ok:main" {
		t.Fatalf("steps %s", got)
	}

	tools.Failures = map[string][]error{"jira.create_issue": {&driver.ToolError{Text: "project does not exist"}}}
	failed, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d2", "fp2"))
	if status := waitDone(t, pool, failed); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	steps := subSteps(t, pool, failed)
	if got := kinds(steps); got != "model_call:ok action:failed:jira.create_issue" { // the failure notice is no step
		t.Fatalf("steps %s", got)
	}
	if !strings.Contains(steps[1].Error, "project does not exist") {
		t.Fatalf("error of the action %q", steps[1].Error)
	}
}

func TestApprovalRequestIsNoStep(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	id, wait, fp := waitApproval(t, eng, ch)
	if err := eng.Resolve(tenant.Background(), wait, driver.Person{ID: "lead", Login: "lead"}, fp, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	for _, s := range subSteps(t, pool, id) {
		if s.State == "approving" {
			t.Fatalf("a step of approval: %s", s)
		}
	}
}

// Without channels the delivery fails as not configured.
func TestDeliveryNotConfigured(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Channels = nil
	eng := startWith(t, pool, drv, nil)
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	waitDone(t, pool, id)
	steps := subSteps(t, pool, id)
	if got := kinds(steps); got != "model_call:ok delivery:failed:chat" || !strings.Contains(steps[1].Error, "not configured") {
		t.Fatalf("steps %s %q", got, fmt.Sprint(steps))
	}
}

// Eval runs the model without a run: no steps, no events.
func TestEvaluateWritesNoSteps(t *testing.T) {
	pool := newDB(t)
	model := &stub.Model{Outputs: []string{`{"answer":"a"}`}, Steps: [][]driver.StepEvent{call("1", driver.Usage{InputTokens: 1}, "")}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(pool, drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := run.Scenario{Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise", OutputSchema: json.RawMessage(`{"type":"object"}`)}
	if _, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(tenant.Background(), `SELECT (SELECT count(*) FROM run_steps) + (SELECT count(*) FROM journal_events)`).Scan(&n)
	if n != 0 {
		t.Fatalf("eval wrote %d rows", n)
	}
}
