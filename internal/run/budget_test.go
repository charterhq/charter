package run_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
)

// The budgets of calls are of the run: the attempt after a failed validation is told what the first one
// called, so the two together stay within max_tool_calls and max_steps.
func TestToolCallsSpentAcrossAttempts(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{}`, `{"verdict":"noise"}`},
		Usage: &driver.Usage{InputTokens: 10, OutputTokens: 2, ToolCalls: 3, ModelCalls: 2, Model: "stub", Provider: "stub", FinishReason: "stop"}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, _ := eng.Accept(context.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	if got := fmt.Sprint(model.Spent, model.SpentSteps); got != "[0 3] [0 2]" {
		t.Fatalf("spent per attempt %s", got)
	}
	if n := count(t, pool, `SELECT model_calls FROM runs WHERE id = $1`, id); n != 4 {
		t.Fatalf("model calls of the run %d", n)
	}
}
