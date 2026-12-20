package api_test

import (
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/tenant"
)

// Only the platform stops a run; the answers tell a stop, a repeat, a finished run, a run that acts and
// a missing one apart.
func TestCancelRunAPI(t *testing.T) {
	e := setup(t, advise, `{"verdict":"noise"}`)
	e.s.Platform = map[string]bool{"lead": true}
	_, out := launch(t, e, "kestra-token")
	runs, _ := out["runs"].([]any)
	if len(runs) == 0 {
		t.Fatalf("launch %v", out)
	}
	id := runs[0].(map[string]any)["run_id"].(string)
	waitStatus(t, e, id)
	path := "/v1/runs/" + id + "/cancel"
	body := map[string]string{"reason": "old version"}

	if code, _ := call(t, e, "POST", path, "kestra-token", body); code != http.StatusForbidden {
		t.Fatalf("not the platform: %d", code)
	}
	if code, out := call(t, e, "POST", path, "cli-token", map[string]string{"reason": " "}); code != http.StatusBadRequest {
		t.Fatalf("no reason: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", path, "cli-token", body); code != http.StatusConflict || out["code"] != "run_finished" || out["status"] != "ok" {
		t.Fatalf("finished: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/runs/00000000-0000-0000-0000-000000000001/cancel", "cli-token", body); code != http.StatusNotFound {
		t.Fatalf("missing: %d", code)
	}

	// put the run back in the model step and in the action by hand: the windows are short
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE runs SET state = 'executing', status = '' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, e, "POST", path, "cli-token", body); code != http.StatusConflict || out["code"] != "run_acting" || out["state"] != "executing" {
		t.Fatalf("acting: %d %v", code, out)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE runs SET state = 'model' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, e, "POST", path, "cli-token", body)
	if code != http.StatusOK || out["status"] != "cancelled" || out["by"] != "lead" || out["state_was"] != "model" || out["already"] != false {
		t.Fatalf("stop: %d %v", code, out)
	}
	code, out = call(t, e, "POST", path, "cli-token", map[string]string{"reason": "again"})
	if code != http.StatusOK || out["already"] != true || out["reason"] != "old version" {
		t.Fatalf("repeat: %d %v", code, out)
	}
	if status := waitStatus(t, e, id); status != "cancelled" {
		t.Fatalf("status %q", status)
	}
	// one stop, one row: the repeat changed nothing
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'run.cancel' AND target = $1 AND actor_token = 'lead'`, id).
		Scan(&n); err != nil || n != 1 {
		t.Fatalf("the stop in the log: %d %v", n, err)
	}
}
