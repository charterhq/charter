package pkg_test

import "testing"

// Parameters of the model a scenario names go over those of the agent; the rest of the agent's stay,
// and a scenario without its own has the agent's.
func TestScenarioModelParams(t *testing.T) {
	m := example(t)
	agent := stored(t, m).Scenarios["classify"].ModelParams
	if len(agent) == 0 || agent["reasoning"] == "high" {
		t.Fatalf("the example has no parameters to go over: %v", agent)
	}

	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: advise\n  model_params: {reasoning: high}\n")
	got := stored(t, m).Scenarios["classify"].ModelParams
	if got["reasoning"] != "high" {
		t.Fatalf("the scenario's parameter is not taken: %v", got)
	}
	for k, v := range agent {
		if k != "reasoning" && got[k] != v {
			t.Fatalf("%s of the agent is lost: %v", k, got)
		}
	}
}
