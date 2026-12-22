package pkg_test

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/pkg"
)

// A trigger of type run names another scenario of the agent and does not come back to itself.
func TestRunTriggers(t *testing.T) {
	for source, want := range map[string]string{"nothing": "names a scenario of the agent", "classify": "starts after itself"} {
		m := example(t)
		replace(m, "scenarios/classify/scenario.yml", "  triggers:\n", "  triggers:\n    - {type: run, source: "+source+"}\n")
		_, problems := pkg.Load(m)
		if problems == nil || !strings.Contains(problems.Error(), want) {
			t.Errorf("source %s: problems %v, want %q", source, problems, want)
		}
	}
}
