package pkg_test

import (
	"encoding/json"
	"testing"

	"github.com/charterhq/charter/internal/pkg"
)

// spec.journal.bodies: false reaches every scenario of the agent; without it bodies stay on.
func TestJournalBodies(t *testing.T) {
	for _, c := range []struct {
		yaml string
		off  bool
	}{{"", false}, {"  journal: {bodies: true}\n", false}, {"  journal: {bodies: false}\n", true}} {
		m := example(t)
		replace(m, "agent.yml", "  memory: none\n", "  memory: none\n"+c.yaml)
		p, problems := pkg.Load(m)
		if problems != nil {
			t.Fatal(problems)
		}
		raw, err := pkg.Compile(p)
		if err != nil {
			t.Fatal(err)
		}
		var st pkg.Stored
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		for name, s := range st.Scenarios {
			if s.NoJournalBodies != c.off {
				t.Errorf("%q: scenario %s no bodies = %v", c.yaml, name, s.NoJournalBodies)
			}
		}
	}
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  journal: {bodies: maybe}\n")
	if _, problems := pkg.Load(m); problems == nil {
		t.Fatal("a wrong value of journal.bodies loads")
	}
}
