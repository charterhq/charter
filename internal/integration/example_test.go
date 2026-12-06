package integration_test

import (
	"os"
	"testing"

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
