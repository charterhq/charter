package integration_test

import (
	"os"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
)

// The example of the repository parses and passes the static check.
func TestExampleFile(t *testing.T) {
	b, err := os.ReadFile("../../examples/integrations.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := integration.ParseFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := integration.Check(f, integration.CheckEnv{BackendOn: func(string) bool { return true }}); e != nil {
		t.Fatal(e)
	}
}

// A tool call is bounded by the step timeout of the installation, a minute less.
func TestCallTimeoutFollowsStep(t *testing.T) {
	file := func(call string) *integration.File {
		f, err := integration.ParseFile([]byte(`apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
mcp_servers:
  - {name: one, url: "https://x.example.com/mcp", refs: [tracker], auth: {type: none}, call_timeout: ` + call + `}
`))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	env := integration.CheckEnv{BackendOn: func(string) bool { return true }, StepTimeout: 30 * time.Minute}
	if _, e := integration.Check(file("29m"), env); e != nil {
		t.Fatalf("29m under a 30m step: %+v", e)
	}
	if _, e := integration.Check(file("29m30s"), env); e == nil {
		t.Fatal("29m30s under a 30m step must be refused")
	}
}
