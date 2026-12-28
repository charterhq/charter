package run_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// A run without room for the answer stops: nothing changes, the place it answers in is told why in plain words, the
// journal keeps the numbers and whose limit it was.
func TestTokenLimitStopsRun(t *testing.T) {
	for name, tc := range map[string]struct {
		scn          func(*run.Scenario)
		installation int
		after        string
		limit        int
		by, at       string
	}{
		"of the package":            {nil, 0, "store.search", 40_000, "package", "store.search"},
		"of the installation":       {nil, 9_000, "", 9_000, "installation", ""},
		"the installation has more": {nil, 90_000, "store.search", 40_000, "package", "store.search"},
		"gathered too much":         {func(s *run.Scenario) { *s = gatherer(nil) }, 0, "", 40_000, "package", "gather lines"},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newDB(t)
			s := advise
			if tc.scn != nil {
				tc.scn(&s)
			}
			s.MaxTokens, s.Template = 40_000, `{{define "failed"}}No digest today.{{end}}{{.output.verdict}}`
			applyAgent(t, pool, s)
			model := &stub.Model{Errors: []error{&driver.ErrBudget{Limit: tc.limit, Spent: 39_000, Needed: 41_000, After: tc.after}}}
			cfg := testConfig()
			cfg.MaxTokens = tc.installation
			eng, tools, ch := startWithConfig(t, pool, model, cfg)
			tools.Results = map[string]string{"store.lines": `{"found":1,"lines":[{"id":1}]}`}
			id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
			if err != nil {
				t.Fatal(err)
			}
			if got := waitDone(t, pool, id); got != run.StatusBudgetExceeded {
				t.Fatalf("%s: %s", got, runError(t, pool, id))
			}
			if model.Calls != 1 || model.Limits[0] != tc.limit {
				t.Errorf("%d calls, limits %v", model.Calls, model.Limits)
			}
			evs := eventsOf(t, pool, id, "run.budget")
			var e struct {
				Limit, Spent, Needed int
				By, At               string
			}
			if len(evs) != 1 || json.Unmarshal(evs[0], &e) != nil || e.Limit != tc.limit || e.By != tc.by || e.At != tc.at || e.Spent != 39_000 || e.Needed != 41_000 {
				t.Errorf("journal %v", evs)
			}
			if msg, ok := ch.LastPost(); !ok || ch.PostCount() != 1 || !strings.Contains(msg.Text, "No digest today.") || !strings.Contains(msg.Text, "read more than its limit allows") {
				t.Errorf("told %+v", msg)
			}
		})
	}
}

// A second attempt knows what the first one took, and a version stored before the field has its limit all the same.
func TestTokensOfEarlierAttempts(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	if _, err := pool.Exec(tenant.Background(), `UPDATE agent_versions SET package = jsonb_set(package, '{agent}',
		jsonb_build_object('spec', jsonb_build_object('budgets', jsonb_build_object('max_tokens_per_run', 7000))))`); err != nil {
		t.Fatal(err)
	}
	model := &stub.Model{Outputs: []string{`{}`, `{"verdict":"noise"}`}, Usage: &driver.Usage{InputTokens: 1000, OutputTokens: 50, ModelCalls: 1}}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := waitDone(t, pool, id); got != run.StatusOK {
		t.Fatalf("%s: %s", got, runError(t, pool, id))
	}
	if len(model.Limits) != 2 || model.Limits[0] != 7000 || model.Limits[1] != 7000 || model.SpentTokens[0] != 0 || model.SpentTokens[1] != 1050 {
		t.Errorf("limits %v, spent %v", model.Limits, model.SpentTokens)
	}
}

// A case of an evaluation keeps to the limit a live run has: else the set passes and the agent stops.
func TestTokenLimitInEvaluation(t *testing.T) {
	pool := newDB(t)
	model := &stub.Model{Errors: []error{&driver.ErrBudget{Limit: 500, Spent: 0, Needed: 1200}}}
	eng, _, _, _ := startEngine(t, pool, model)
	s := advise
	s.MaxTokens = 500
	res, err := eng.Evaluate(tenant.Background(), "alert-triage", s, nil, nil, json.RawMessage(`{"alertname":"DiskFull","instance":"db01"}`), run.EvalOptions{})
	if err != nil || !strings.Contains(res.Problem, "the token limit of the run is reached") || model.Limits[0] != 500 {
		t.Errorf("%+v, %v", res, err)
	}
}
