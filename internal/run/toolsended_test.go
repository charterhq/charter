package run_test

import (
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// People reading a run see that the model answered with no tools left. Going round is a habit of the model and no limit
// the owner could move: nothing is said of it.
func TestToolsEndedInJournal(t *testing.T) {
	for why, want := range map[string]int{driver.EndedSteps: 1, driver.EndedCalls: 1, driver.EndedRound: 0, "": 0} {
		pool := newDB(t)
		applyAgent(t, pool, advise)
		eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, ToolsEnded: why})
		id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
		if err != nil {
			t.Fatal(err)
		}
		if status := waitDone(t, pool, id); status != run.StatusOK {
			t.Fatalf("status %q", status)
		}
		if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.tools_ended' AND step_seq IS NOT NULL AND data ->> 'reason' = '`+why+`'`, id); n != want {
			t.Errorf("%q: %d events", why, n)
		}
	}
}
