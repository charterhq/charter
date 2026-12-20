package run_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// adviseSaying answers without an action; its output allows no field beyond summary, so the field of
// the result must be gone before the check.
func adviseSaying() run.Scenario {
	scn := actNow()
	scn.Autonomy, scn.Action = "advise", ""
	scn.OutputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["summary"],"properties":{"summary":{"type":"string"}}}`)
	scn.Outcomes = triageOutcomes
	return scn
}

func outcomeWarnings(t *testing.T, pool *pgxpool.Pool, id string) []string {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `
		SELECT (data ->> 'reason') || '/' || (data ->> 'outcome') FROM journal_events
		WHERE run_id = $1 AND kind = 'run.warning' AND data ->> 'reason' LIKE 'outcome%' AND step_seq IS NOT NULL ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

// Story 3, scenarios 3 and 4: the model names a result of the list and the run ends ok – it is
// recorded, source "agent"; a result not of the list, or a run that does not end ok, gets a warning
// and no result; null says nothing.
func TestAgentOutcome(t *testing.T) {
	cases := []struct {
		name    string
		outputs []string
		status  string
		result  string // id/source, empty – none
		warning string
	}{
		{"named ok", []string{`{"summary":"Disk full","_charter_outcome":"ticket_created"}`}, run.StatusOK, "ticket_created/agent", ""},
		{"not of the list", []string{`{"summary":"Disk full","_charter_outcome":"fixed"}`}, run.StatusOK, "", "outcome_unknown/fixed"},
		{"null", []string{`{"summary":"Disk full","_charter_outcome":null}`}, run.StatusOK, "", ""},
		{"not ok", []string{`{"_charter_outcome":"refused"}`}, run.StatusInvalid, "", "outcome_not_ok/refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pool := newDB(t)
			applyAgent(t, pool, adviseSaying())
			model := &stub.Model{Outputs: c.outputs}
			eng, _, _, _ := startEngine(t, pool, model)
			id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
			if status := waitDone(t, pool, id); status != c.status {
				t.Fatalf("status %s", status)
			}
			r := result(t, pool, id)
			got := ""
			if r.id != nil {
				got = *r.id + "/" + ptr(r.source)
			}
			if got != c.result || !r.declared {
				t.Fatalf("result %q declared %v", got, r.declared)
			}
			if w := strings.Join(outcomeWarnings(t, pool, id), ","); w != c.warning {
				t.Fatalf("warnings %q", w)
			}
			var output string
			_ = pool.QueryRow(tenant.Background(), `SELECT coalesce(output::text, '') FROM runs WHERE id = $1`, id).Scan(&output)
			if strings.Contains(output, run.OutcomeField) {
				t.Fatalf("the field stayed in the output: %s", output)
			}
			if !strings.Contains(model.Instructions[0], "- ticket_created: Ticket created") ||
				!strings.Contains(string(model.Schemas[0]), run.OutcomeField) {
				t.Fatal("the model was not asked for the result")
			}
		})
	}
}

// Story 3, scenario 5: an action set its result and the model named another – the action stands, the
// words are in the history as not accepted.
func TestAgentOutcomeLosesToAction(t *testing.T) {
	pool := newDB(t)
	scn := actNow()
	scn.Outcomes, scn.ActionOutcome = triageOutcomes, "ticket_created"
	applyAgent(t, pool, scn)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full","_charter_outcome":"refused"}`}})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	r := result(t, pool, id)
	if ptr(r.id) != "ticket_created" || ptr(r.source) != "action" || ptr(r.eff) != "positive" ||
		strings.Join(r.history, ",") != "ticket_created/action/true,refused/agent/false" {
		t.Fatalf("result %s/%s history %v", ptr(r.id), ptr(r.source), r.history)
	}
}
