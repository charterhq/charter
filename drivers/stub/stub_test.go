package stub_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// A scripted model calls a tool, then the model fails with 5xx; the next attempt calls the same tool
// again and the one after calls it with other arguments.
func TestScriptedModelCallsTools(t *testing.T) {
	tools := &stub.Tools{}
	m := &stub.Model{
		ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue", Args: `{"a":1}`}}, {{Tool: "jira.create_issue", Args: `{"a":1}`}},
			{{Tool: "jira.create_issue", Args: `{"a":2}`}}},
		Errors: []error{errors.New("bifrost: HTTP 502: bad gateway")},
	}
	scope := driver.ToolScope{RunID: "r", Agent: "a", Via: driver.ViaLoop, Entry: 1, Attempt: 1, Declared: []string{"jira.create_issue"}}
	req := driver.StepRequest{Agent: "a", Tools: scope.Declared, ToolPort: tools.For(scope)}
	if _, err := m.Run(tenant.Background(), req); err == nil {
		t.Fatal("first call fails with 5xx")
	}
	scope.Attempt = 2
	req.ToolPort = tools.For(scope)
	req.AlreadyDone = []driver.DoneCall{{Tool: "jira.create_issue", Args: `{"a":1}`, Result: `{"ref":"stub-1"}`}}
	if _, err := m.Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(tenant.Background(), req); err != nil {
		t.Fatal(err)
	}
	if tools.CallCount() != 3 || len(m.ToolResults) != 3 || len(m.Done[1]) != 1 {
		t.Fatalf("calls %d results %v done %v", tools.CallCount(), m.ToolResults, m.Done)
	}
	sc := tools.ScopeList()
	if sc[len(sc)-1].Attempt != 2 || sc[0].Via != driver.ViaLoop {
		t.Fatalf("scopes %+v", sc)
	}
}

// An unknown outcome stops the step with the error of the port.
func TestScriptedModelStopsOnUnknown(t *testing.T) {
	tools := &stub.Tools{Deny: map[string]error{"jira.create_issue": fmt.Errorf("lost: %w", driver.ErrOutcomeUnknown)}}
	m := &stub.Model{ToolCalls: [][]stub.ToolCall{{{Tool: "jira.create_issue"}, {Tool: "jira.get_issue"}}}}
	_, err := m.Run(tenant.Background(), driver.StepRequest{ToolPort: tools.For(driver.ToolScope{})})
	if !errors.Is(err, driver.ErrOutcomeUnknown) || tools.CallCount() != 0 {
		t.Fatalf("err %v calls %d", err, tools.CallCount())
	}
}
