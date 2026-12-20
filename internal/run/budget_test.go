package run_test

import (
	"fmt"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The budgets of calls are of the run: the attempt after a failed validation is told what the first one
// called, so the two together stay within max_tool_calls and max_steps.
func TestToolCallsSpentAcrossAttempts(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{}`, `{"verdict":"noise"}`},
		Usage: &driver.Usage{InputTokens: 10, OutputTokens: 2, ToolCalls: 3, ModelCalls: 2, Model: "stub", Provider: "stub", FinishReason: "stop"}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	if got := fmt.Sprint(model.Spent, model.SpentSteps); got != "[0 3] [0 2]" {
		t.Fatalf("spent per attempt %s", got)
	}
	if n := count(t, pool, `SELECT model_calls FROM runs WHERE id = $1`, id); n != 4 {
		t.Fatalf("model calls of the run %d", n)
	}
}

// A run without an answer leaves the notice of its failure in the journal: it is not a step, and people
// reading the run would not know it went. A run with no place to answer in sends none and has no event.
func TestFailureNoticeInJournal(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{}`}})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %q", status)
	}
	if ch.PostCount() != 1 {
		t.Fatalf("posts %d", ch.PostCount())
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.failure_notice'
		AND data ->> 'delivered' = 'true' AND data ->> 'status' = 'invalid'`, id); n != 1 {
		t.Fatalf("notice events %d", n)
	}
	id, _, _ = eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d2", "fp2"))
	waitDone(t, pool, id)
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.failure_notice'`, id); n != 0 {
		t.Fatalf("notice events without a place to answer %d", n)
	}
}
