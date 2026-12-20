package run_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

// stepBody is a step under a stage with its body, if any.
type stepBody struct {
	Seq                       int64
	Kind, Name                string
	HasBody, Stored           bool
	Input, Output             *string
	InBytes, OutBytes         int
	InTruncated, OutTruncated bool
}

func stepBodies(t *testing.T, pool *pgxpool.Pool, id string) []stepBody {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `
		SELECT s.seq, s.kind, s.name, s.has_body, b.run_id IS NOT NULL, b.input, b.output,
		       coalesce(b.input_bytes, 0), coalesce(b.output_bytes, 0), coalesce(b.input_truncated, false), coalesce(b.output_truncated, false)
		FROM run_steps s LEFT JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq
		WHERE s.run_id = $1 AND s.kind <> 'stage' ORDER BY s.seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []stepBody
	for rows.Next() {
		var b stepBody
		if err := rows.Scan(&b.Seq, &b.Kind, &b.Name, &b.HasBody, &b.Stored, &b.Input, &b.Output,
			&b.InBytes, &b.OutBytes, &b.InTruncated, &b.OutTruncated); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func toolOut(n, name, input, output string) []driver.StepEvent {
	return []driver.StepEvent{{Kind: driver.ToolCalled, ID: "t" + n, Tool: name, Input: json.RawMessage(input)},
		{Kind: driver.ToolAnswered, ID: "t" + n, Tool: name, Output: json.RawMessage(output)}}
}

// History 2: a model call keeps only what it added and its answer; the run input and tool results are
// references; a tool keeps its arguments and result; the delivery its text and the posted message;
// the instructions are kept once, by hash, and named on the run.
func TestBodies(t *testing.T) {
	pool := newDB(t)
	scn := advise
	scn.Instructions = "rules of triage"
	applyAgent(t, pool, scn)
	u := driver.Usage{InputTokens: 10, OutputTokens: 2}
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{cat(
		[]driver.StepEvent{{Kind: driver.ModelCallStarted, ID: "m1", Call: &driver.ModelCall{Messages: []driver.CallMessage{
			{Role: "user", Source: driver.SourceInput, Text: `{"alertname":"DiskFull"}`, Files: []driver.CallFile{{ID: "f1", Name: "shot.png", MediaType: "image/png"}}},
			{Role: "user", Source: driver.SourceFeedback, Text: "fix the verdict"},
		}}}, {Kind: driver.ModelCallEnded, ID: "m1", Call: &driver.ModelCall{Usage: u, Response: &driver.CallMessage{
			Role: "assistant", Source: driver.SourceModel, ToolCalls: []driver.CallTool{{ID: "t1", Tool: "metrics.query", Input: json.RawMessage(`{"q":"x"}`)}}}}}},
		toolOut("1", "metrics.query", `{"q":"x"}`, `{"v":1}`),
		[]driver.StepEvent{{Kind: driver.ModelCallStarted, ID: "m2", Call: &driver.ModelCall{Messages: []driver.CallMessage{
			{Role: "tool", Source: driver.SourceTool, ToolCallID: "t1", Text: `{"v":1}`},
			{Role: "tool", Source: driver.SourceTool, ToolCallID: "unknown", Text: "error: no such tool"},
		}}}, {Kind: driver.ModelCallEnded, ID: "m2", Call: &driver.ModelCall{Usage: u, Response: &driver.CallMessage{
			Role: "assistant", Source: driver.SourceModel, Text: `{"verdict":"noise"}`}}}},
	)}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	b := stepBodies(t, pool, id)
	if len(b) != 5 {
		t.Fatalf("steps %+v", b)
	}
	if b[3].Kind != "delivery" || b[3].HasBody { // the delivery groups the messages, it has no body of its own
		t.Fatalf("delivery %+v", b[3])
	}
	b = append(b[:3:3], b[4])
	for _, s := range b {
		if !s.HasBody || !s.Stored {
			t.Fatalf("step %d %s without a body", s.Seq, s.Kind)
		}
	}
	call1, tl, call2, del := b[0], b[1], b[2], b[3]
	if got := str(call1.Input); got != `[{"files":[{"id":"f1","name":"shot.png","media_type":"image/png"}],"ref":"run.input"},`+
		`{"role":"user","source":"feedback","text":"fix the verdict"}]` {
		t.Fatalf("input of call 1 %s", got)
	}
	if got := str(call1.Output); got != `{"role":"assistant","source":"model","tool_calls":[{"id":"t1","tool":"metrics.query","input":{"q":"x"}}]}` {
		t.Fatalf("output of call 1 %s", got)
	}
	if str(tl.Input) != `{"q":"x"}` || str(tl.Output) != `{"v":1}` {
		t.Fatalf("tool body %s %s", str(tl.Input), str(tl.Output))
	}
	// a result of a written tool step is a reference to it; one the journal does not have stays as it is
	want := `[{"ref":"step","seq":` + jsonInt(tl.Seq) + `},{"role":"tool","source":"tool","text":"error: no such tool","tool_call_id":"unknown"}]`
	if got := str(call2.Input); got != want {
		t.Fatalf("input of call 2 %s, want %s", got, want)
	}
	if str(call2.Output) != `{"role":"assistant","source":"model","text":"{\"verdict\":\"noise\"}"}` {
		t.Fatalf("output of call 2 %s", str(call2.Output))
	}
	if del.Kind != "message" || del.Input == nil || *del.Input == "" || !strings.Contains(str(del.Output), `"id":"post-1"`) {
		t.Fatalf("delivery body %s %s", str(del.Input), str(del.Output))
	}
	sum := sha256.Sum256([]byte("rules of triage"))
	var hash, text string
	if err := pool.QueryRow(tenant.Background(), `SELECT r.instructions_hash, i.text FROM runs r
		JOIN run_instructions i ON i.hash = r.instructions_hash WHERE r.id = $1`, id).Scan(&hash, &text); err != nil {
		t.Fatal(err)
	}
	if hash != hex.EncodeToString(sum[:]) || text != "rules of triage" {
		t.Fatalf("instructions %s %q", hash, text)
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Instructions in use get younger at most once a day: a second run within the day leaves their age,
// a run after a day refreshes it.
func TestInstructionsAge(t *testing.T) {
	pool := newDB(t)
	scn := advise
	scn.Instructions = "rules of triage"
	applyAgent(t, pool, scn)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	ctx := tenant.Background()
	age := func() time.Duration {
		var d float64
		if err := pool.QueryRow(ctx, `SELECT extract(epoch FROM now() - created_at) FROM run_instructions`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return time.Duration(d * float64(time.Second))
	}
	for i, c := range []struct {
		set     string
		younger bool
	}{{"now() - interval '1 hour'", false}, {"now() - interval '2 days'", true}} {
		first, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("a"+string(rune('0'+i)), "fa"+string(rune('0'+i))))
		waitDone(t, pool, first)
		if _, err := pool.Exec(ctx, `UPDATE run_instructions SET created_at = `+c.set); err != nil {
			t.Fatal(err)
		}
		before := age()
		next, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("b"+string(rune('0'+i)), "fb"+string(rune('0'+i))))
		waitDone(t, pool, next)
		if got := age() < time.Minute; got != c.younger || !c.younger && age() < before-time.Second {
			t.Fatalf("%s: age %v before %v", c.set, age(), before)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM run_instructions`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("instructions %d %v", n, err)
	}
}

// The action keeps the parameters of its draft and the answer of the tool; a failed one keeps the error.
func TestActionBody(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, tools, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ok, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	waitDone(t, pool, ok)
	var action stepBody
	for _, s := range stepBodies(t, pool, ok) {
		if s.Kind == "action" {
			action = s
		}
	}
	if !strings.Contains(str(action.Input), `"Disk full"`) || action.Output == nil || *action.Output == "" {
		t.Fatalf("action body %s %s", str(action.Input), str(action.Output))
	}

	tools.Failures = map[string][]error{"jira.create_issue": {&driver.ToolError{Text: "project does not exist"}}}
	failed, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d2", "fp2"))
	waitDone(t, pool, failed)
	for _, s := range stepBodies(t, pool, failed) {
		if s.Kind == "action" && !strings.Contains(str(s.Output), "project does not exist") {
			t.Fatalf("failed action body %s", str(s.Output))
		}
	}
}

// A body is masked first and clipped after, on a rune boundary, with the size of what was masked; the
// bodies of a run stop at their limit with one run.warning, the steps go on.
func TestBodiesClipAndBudget(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	long := `"` + strings.Repeat("é", 1500) + ` canary-secret-0001"`
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{cat(
		toolOut("1", "logs.search", `{}`, long),
		toolOut("2", "logs.search", `{}`, `{"n":2}`),
		toolOut("3", "logs.search", `{}`, `{"n":3}`),
	)}}
	cfg := testConfig()
	cfg.MaxBody = 1024
	cfg.MaxRunBodies = 1030 // the first tool and the input of the second; the output of the second is over
	cfg.Masker = secret.NewSet([]string{"canary-secret-0001"})
	eng, _, _ := startWithConfig(t, pool, model, cfg)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	b := stepBodies(t, pool, id)
	first := b[0]
	out := str(first.Output)
	if !first.OutTruncated || len(out) > 1024 || !utf8.ValidString(out) || first.OutBytes != len(strings.Replace(long, "canary-secret-0001", "[masked]", 1)) {
		t.Fatalf("clipped body: truncated %v, %d bytes of %d, valid %v", first.OutTruncated, len(out), first.OutBytes, utf8.ValidString(out))
	}
	if b[1].Output != nil || b[2].HasBody || b[2].Stored {
		t.Fatalf("bodies over the limit: %+v %+v", b[1], b[2])
	}
	if got := kinds(subSteps(t, pool, id)); got != "tool_call:ok:logs.search tool_call:ok:logs.search tool_call:ok:logs.search model_call:ok delivery:ok:chat message:ok:main" {
		t.Fatalf("steps %s", got)
	}
	var warnings int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.warning'`, id).Scan(&warnings); err != nil || warnings != 1 {
		t.Fatalf("warnings %d %v", warnings, err)
	}
}

// Bodies off for the installation or for the agent: steps without bodies and no instructions.
func TestBodiesOff(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  func(*run.Config)
		scn  func(*run.Scenario)
	}{
		{"installation", func(c *run.Config) { c.BodiesOff = true }, func(*run.Scenario) {}},
		{"agent", func(*run.Config) {}, func(s *run.Scenario) { s.NoJournalBodies = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			pool := newDB(t)
			scn := advise
			scn.Instructions = "rules"
			c.scn(&scn)
			applyAgent(t, pool, scn)
			cfg := testConfig()
			c.cfg(&cfg)
			model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{cat(
				call("1", driver.Usage{InputTokens: 1}, ""), toolOut("1", "logs.search", `{}`, `{"n":1}`))}}
			eng, _, _ := startWithConfig(t, pool, model, cfg)
			id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
			waitDone(t, pool, id)
			b := stepBodies(t, pool, id)
			if len(b) != 4 {
				t.Fatalf("steps %+v", b)
			}
			for _, s := range b {
				if s.HasBody || s.Stored {
					t.Fatalf("a body with bodies off: %+v", s)
				}
			}
			var n int
			if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_instructions`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("instructions %d %v", n, err)
			}
		})
	}
}
