package run_test

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// quoteScenario reads an issue and pages and checks that each finding quotes the issue or a page of
// the object; mode is "" for problems or "warning: " for warnings.
func quoteScenario(mode string) run.Scenario {
	scn := advise
	scn.Level = 2
	scn.Tools = []string{"tracker.get_issue", "wiki.get_page"}
	scn.OutputSchema = json.RawMessage(`{"type":"object","required":["verdict"]}`)
	scn.Checks = &run.Checks{Template: `{{- range $i, $f := .output.findings }}{{ with quote $f.quote "tracker.get_issue" (source "wiki.get_page" "id" $.output.pages) }}` +
		mode + `finding {{ add $i 1 }}: quote {{ . }}
{{ end }}{{ end -}}`}
	return scn
}

var reads = []stub.ToolCall{
	{Tool: "tracker.get_issue", Args: `{"key":"DOC-1"}`},
	{Tool: "wiki.get_page", Args: `{"id":"100"}`},
	{Tool: "wiki.get_page", Args: `{"id":"200"}`},
	{Tool: "wiki.get_page", Args: `{"id":"300"}`},
}

func quoteTools(tools *stub.Tools) {
	tools.Answers = map[string]string{
		`tracker.get_issue {"key":"DOC-1"}`: `{"description":"The service <b>answers</b> within two seconds."}`,
		`wiki.get_page {"id":"100"}`:        `{"body":"At most &laquo;100&raquo; requests a minute."}`,
		`wiki.get_page {"id":"200"}`:        `{"body":"General rules of the platform."}`,
		`wiki.get_page {"id":"300"}`:        "\"{\\\"body\\\":\\\"The start of a long page\\n[cut: 30 of 900 bytes]\"",
	}
}

const quoted = `{"verdict":"questions","pages":["100","300"],"findings":[
	{"quote":"answers within two seconds"},{"quote":"at most «100» requests"},
	{"quote":"general rules of the platform"},{"quote":"never written"}]}`

type quotesEvent struct {
	Quotes struct {
		Checked   int            `json:"checked"`
		ByOutcome map[string]int `json:"by_outcome"`
	} `json:"quotes"`
	Problems []string `json:"problems"`
	Warnings []string `json:"warnings"`
}

func quoteEvents(t *testing.T, pool *pgxpool.Pool, id string) []quotesEvent {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `SELECT data FROM journal_events WHERE run_id = $1 AND kind = 'run.checks' ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []quotesEvent
	for rows.Next() {
		var b []byte
		_ = rows.Scan(&b)
		var ev quotesEvent
		_ = json.Unmarshal(b, &ev)
		out = append(out, ev)
	}
	return out
}

// Quotes in the warning mode: every outcome is counted, the answer is taken, what was read is gone
// once the run is recorded.
func TestQuotesWarn(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, quoteScenario("warning: "))
	model := &stub.Model{Outputs: []string{quoted}, ToolCalls: [][]stub.ToolCall{reads}}
	eng, tools, _, _ := startEngine(t, pool, model)
	quoteTools(tools)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("q1", "fp-q1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	evs := quoteEvents(t, pool, id)
	if len(evs) != 1 {
		t.Fatalf("events %+v", evs)
	}
	q := evs[0].Quotes
	// found: issue and page 100; other source: page 200; unverifiable: page 300 is cut
	if q.Checked != 4 || q.ByOutcome["found"] != 2 || q.ByOutcome["other_source"] != 1 || q.ByOutcome["unverifiable"] != 1 ||
		len(evs[0].Warnings) != 2 || len(evs[0].Problems) != 0 {
		t.Fatalf("quotes %+v", evs[0])
	}
	var left int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_sources WHERE run_id = $1`, id).Scan(&left)
	if left != 0 {
		t.Fatalf("%d sources left after the run", left)
	}
}

// Quotes in the strict mode: the answer goes back, the new attempt gets what was read and does not
// read it again.
func TestQuotesRetryKnowsWhatWasRead(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, quoteScenario(""))
	fixed := `{"verdict":"questions","pages":["100"],"findings":[{"quote":"answers within two seconds"}]}`
	model := &stub.Model{Outputs: []string{quoted, fixed}, ToolCalls: [][]stub.ToolCall{reads}}
	eng, tools, _, _ := startEngine(t, pool, model)
	quoteTools(tools)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("q2", "fp-q2"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if model.CallCount() != 2 || tools.CallCount() != 4 {
		t.Fatalf("model calls %d, tool calls %d", model.CallCount(), tools.CallCount())
	}
	if len(model.Read[1]) != 4 || model.Read[1][1].Tool != "wiki.get_page" || string(model.Read[1][1].Args) != `{"id":"100"}` {
		t.Fatalf("the retry did not get what was read: %+v", model.Read[1])
	}
	evs := quoteEvents(t, pool, id)
	if len(evs) != 2 || len(evs[0].Problems) != 2 || len(evs[1].Problems) != 0 {
		t.Fatalf("events %+v", evs)
	}
}

// An evaluation searches quotes in what the case read: a quote that is not there fails the case.
func TestEvaluateQuotes(t *testing.T) {
	model := &stub.Model{Outputs: []string{quoted, quoted}, ToolCalls: [][]stub.ToolCall{reads, nil}}
	drv, tools, _, _ := stub.Set(model)
	quoteTools(tools)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Evaluate(tenant.Background(), "a", quoteScenario(""), nil, nil, json.RawMessage(`{}`), run.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Problem != "finding 3: quote other_source\n- finding 4: quote unverifiable" {
		t.Fatalf("eval problem %q", res.Problem)
	}
	if len(model.Read) < 2 || len(model.Read[1]) != 4 {
		t.Fatalf("the second attempt of the case did not get what was read: %+v", model.Read)
	}
}
