package api_test

import (
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/testdb"
)

// SC-005 of spec 022: an installation of one organization on one role that owns the schema and is a
// superuser upgrades without a manual step – the core starts on it, says in the status that the
// policies do not hold its role, and a run goes through as before.
func TestOneSuperuserRole(t *testing.T) {
	testdb.AsOwner(t)
	e := setup(t, advise, `{"verdict":"noise"}`)
	code, st := call(t, e, "GET", "/v1/status", "cli-token", nil)
	tenancy, _ := st["tenancy"].(map[string]any)
	if code != http.StatusOK || tenancy["rls"] != "bypassed" || tenancy["reason"] == "" || tenancy["organizations"] != float64(1) {
		t.Fatalf("status: %d %v", code, st["tenancy"])
	}
	code, out := launch(t, e, "kestra-token")
	if code != http.StatusAccepted {
		t.Fatalf("launch: %d %v", code, out)
	}
	id := out["runs"].([]any)[0].(map[string]any)["run_id"].(string)
	if status := waitStatus(t, e, id); status != run.StatusOK {
		t.Fatalf("status of the run %s", status)
	}
}
