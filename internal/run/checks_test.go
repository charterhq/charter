package run_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// applyChecksAgent publishes the test package with the checks of the result.
func applyChecksAgent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	p, problems := pkg.Load(os.DirFS("testdata/checks-agent"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Agent.Metadata
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: m.Name, Team: m.Team},
		m.Version, "deadbeef", stored); err != nil {
		t.Fatal(err)
	}
}

func reviewRun(t *testing.T, eng *run.Engine, delivery string) string {
	t.Helper()
	env := envelope(delivery, "DOC-"+delivery)
	env.Trigger.Source = "docs"
	env.Connection = "docs"
	env.Payload = []byte(`{"doc":{"id":"DOC-1","text":"The service answers within two seconds."}}`)
	id, _, err := eng.Accept(tenant.Background(), "doc-review", "review", env)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type checksEvent struct {
	Attempt  int            `json:"attempt"`
	Problems []string       `json:"problems"`
	Warnings []string       `json:"warnings"`
	Counts   map[string]int `json:"counts"`
}

func checksEvents(t *testing.T, pool *pgxpool.Pool, id string) []checksEvent {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `SELECT data FROM journal_events WHERE run_id = $1 AND kind = 'run.checks' ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []checksEvent
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		var ev checksEvent
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

const (
	okWithCritical = `{"verdict":"ok","findings":[{"severity":"critical","title":"no limit","quote":"answers within two seconds"}]}`
	blockers       = `{"verdict":"blockers","findings":[{"severity":"critical","title":"no limit","quote":"answers within two seconds"}]}`
)

// A result the checks of the package refuse goes back to the model with the rejected answer; the
// corrected one is taken. Both checks are in the journal with their counts.
func TestChecksSendTheAnswerBack(t *testing.T) {
	pool := newDB(t)
	applyChecksAgent(t, pool)
	model := &stub.Model{Outputs: []string{okWithCritical, blockers}}
	eng, _, _, _ := startEngine(t, pool, model)
	id := reviewRun(t, eng, "c1")
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 2 || !sameJSON(model.Rejected[1], okWithCritical) {
		t.Fatalf("the retry did not get the rejected answer: calls %d, rejected %q", model.CallCount(), model.Rejected)
	}
	evs := checksEvents(t, pool, id)
	if len(evs) != 2 || evs[0].Attempt != 1 || len(evs[0].Problems) != 1 || !strings.Contains(evs[0].Problems[0], "verdict must be blockers: 1 critical") ||
		evs[1].Attempt != 2 || len(evs[1].Problems) != 0 || evs[0].Counts["critical"] != 1 || evs[1].Counts["critical"] != 1 {
		t.Fatalf("check events %+v", evs)
	}
}

// An answer may be corrected twice: a slip of the form does not take the correction the checks need.
func TestSecondCorrection(t *testing.T) {
	pool := newDB(t)
	applyChecksAgent(t, pool)
	model := &stub.Model{Outputs: []string{`{"other":1}`, okWithCritical, blockers}}
	eng, _, _, _ := startEngine(t, pool, model)
	id := reviewRun(t, eng, "c3")
	if status := waitDone(t, pool, id); status != run.StatusOK || model.CallCount() != 3 {
		t.Fatalf("status %q, calls %d", status, model.CallCount())
	}
}

// Three refused answers make the run invalid; the problems are in the journal.
func TestChecksInvalid(t *testing.T) {
	pool := newDB(t)
	applyChecksAgent(t, pool)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{okWithCritical, okWithCritical, okWithCritical}})
	id := reviewRun(t, eng, "c2")
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %q", status)
	}
	if evs := checksEvents(t, pool, id); len(evs) != 3 || len(evs[2].Problems) != 1 {
		t.Fatalf("check events %+v", evs)
	}
}

// A warning is written and the answer is taken.
func TestChecksWarning(t *testing.T) {
	pool := newDB(t)
	applyChecksAgent(t, pool)
	minor := `{"severity":"minor","title":"t","quote":"q"}`
	out := `{"verdict":"questions","findings":[` + strings.Repeat(minor+",", 3) + minor + `]}`
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{out}})
	id := reviewRun(t, eng, "c3")
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if evs := checksEvents(t, pool, id); len(evs) != 1 || len(evs[0].Warnings) != 1 || len(evs[0].Problems) != 0 || evs[0].Counts["minor"] != 4 {
		t.Fatalf("check events %+v", evs)
	}
}

// A checks template that fails is the package's fault: the run fails, it does not go back to the model.
func TestChecksTemplateFails(t *testing.T) {
	pool := newDB(t)
	scn := advise
	scn.Checks = &run.Checks{Template: `{{ index .output.items 5 }}`}
	applyAgent(t, pool, scn)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("c4", "fp-c4"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusFailed || model.CallCount() != 1 {
		t.Fatalf("status %q, calls %d", status, model.CallCount())
	}
	var msg string
	_ = pool.QueryRow(tenant.Background(), `SELECT error FROM runs WHERE id = $1`, id).Scan(&msg)
	if !strings.HasPrefix(msg, "checks of the result:") {
		t.Fatalf("error %q", msg)
	}
}

func sameJSON(a json.RawMessage, b string) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	ax, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return string(ax) == string(by)
}

// A field of the action arguments drawn by a template: the action gets the text, not what the model wrote.
func TestActionRender(t *testing.T) {
	pool := newDB(t)
	scn := actNow()
	scn.ActionInput = "draft"
	scn.ActionRender = map[string]string{"description": `{{ .output.summary }} – {{ len .output.items }} items`}
	applyAgent(t, pool, scn)
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{
		`{"summary":"Disk full","items":[1,2],"draft":{"project":"OPS","description":"model text"}}`}})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("ar1", "fp-ar1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if tools.CallCount() != 1 || !sameJSON(json.RawMessage(tools.Args[0]), `{"project":"OPS","description":"Disk full – 2 items"}`) {
		t.Fatalf("action args %q", tools.Args)
	}
}

// An evaluation checks the result as a live run does, sends the rejected answer back and draws the
// action fields.
func TestEvaluateChecks(t *testing.T) {
	model := &stub.Model{Outputs: []string{okWithCritical, okWithCritical, okWithCritical}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := run.Scenario{Name: "review", Level: 1, ModelClass: "c", OutputSchema: json.RawMessage(`{"type":"object"}`),
		Checks: &run.Checks{Template: `{{ if ne .output.verdict "blockers" }}verdict must be blockers{{ end }}`}}
	res, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempts != 3 || res.Problem != "verdict must be blockers" || !sameJSON(model.Rejected[1], okWithCritical) {
		t.Fatalf("eval %+v, rejected %q", res, model.Rejected)
	}

	model = &stub.Model{Outputs: []string{`{"verdict":"ok","draft":{"body":"x"}}`}}
	drv, _, _, _ = stub.Set(model)
	if eng, err = run.New(newDB(t), drv, run.Config{}); err != nil {
		t.Fatal(err)
	}
	scn = run.Scenario{Name: "review", Level: 1, ModelClass: "c", Autonomy: "act", Action: "tracker.add_comment", ActionInput: "draft",
		ActionRender: map[string]string{"body": `verdict {{ .output.verdict }}, max {{ .params.max }}`}, OutputSchema: json.RawMessage(`{"type":"object"}`)}
	res, err = eng.Evaluate(tenant.Background(), "a", scn, nil, map[string]any{"max": 3}, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil || len(res.Actions) != 1 || !sameJSON(res.Actions[0].Args, `{"body":"verdict ok, max 3"}`) {
		t.Fatalf("eval %+v %v", res, err)
	}
}
