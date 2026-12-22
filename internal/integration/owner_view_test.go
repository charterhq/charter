package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/integration"
)

// An agent that misses nothing says so to its owner with an empty list, as to the platform: the page of the
// agent reads it.
func TestForOwnerKeepsEmptyLists(t *testing.T) {
	v := &integration.AccessView{Agent: "a", Scenarios: []integration.ScenarioAccess{{Scenario: "s", Read: []string{}, Missing: []integration.MissingAccess{}}}}
	b, err := json.Marshal(v.ForOwner())
	if err != nil || !strings.Contains(string(b), `"missing":[]`) || !strings.Contains(string(b), `"read":[]`) {
		t.Fatalf("%s %v", b, err)
	}
}
