package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// The body of a step: stored, expired after its days, none without one; each read goes to the audit;
// the answer is never sniffed as a page; a missing step is 404, a caller outside the platform 403.
func TestJournalBody(t *testing.T) {
	e, _ := journalEnv(t, journal.Options{})
	ctx := tenant.Background()
	_, out := call(t, e, "POST", "/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", "kestra-token",
		map[string]any{"labels": map[string]string{"n": "1"}})
	id := out["runs"].([]any)[0].(map[string]any)["run_id"].(string)
	waitStatus(t, e, id)

	var stored, expired, none int64
	if err := e.pool.QueryRow(ctx, `SELECT seq FROM run_steps WHERE run_id = $1 AND kind = 'stage' ORDER BY seq LIMIT 1`, id).Scan(&none); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `UPDATE run_steps SET has_body = true WHERE run_id = $1 AND kind = 'model_call' RETURNING seq`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO run_step_bodies (run_id, seq, input, output, input_bytes, output_bytes, input_truncated)
		VALUES ($1, $2, '<script>alert(1)</script>', '{"text":"ok"}', 300000, 13, true)
		ON CONFLICT (run_id, seq) DO UPDATE SET input = excluded.input, output = excluded.output,
		input_bytes = excluded.input_bytes, output_bytes = excluded.output_bytes, input_truncated = true`, id, stored); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `UPDATE run_steps SET has_body = true WHERE run_id = $1 AND kind = 'stage' AND state = 'model' RETURNING seq`, id).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM run_step_bodies WHERE run_id = $1 AND seq = $2`, id, expired); err != nil {
		t.Fatal(err)
	}

	body := func(seq int64) string { return fmt.Sprintf("/v1/journal/runs/%s/steps/%d/body", id, seq) }
	req, _ := http.NewRequest("GET", e.srv.URL+body(stored), nil)
	req.Header.Set("Authorization", "Bearer kestra-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", resp.Header)
	}
	_, b := call(t, e, "GET", body(stored), "kestra-token", nil)
	if b["state"] != "stored" || b["input"] != "<script>alert(1)</script>" || b["output"] != `{"text":"ok"}` ||
		b["input_bytes"] != 300000.0 || b["input_truncated"] != true || b["output_truncated"] != false {
		t.Fatalf("stored %v", b)
	}
	if _, b = call(t, e, "GET", body(expired), "kestra-token", nil); b["state"] != "expired" || b["input"] != nil || b["output"] != nil {
		t.Fatalf("expired %v", b)
	}
	if _, b = call(t, e, "GET", body(none), "kestra-token", nil); b["state"] != "none" {
		t.Fatalf("none %v", b)
	}
	var audits int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'journal.body' AND actor_token = 'kestra' AND target = $1`,
		fmt.Sprintf("%s/%d", id, stored)).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit of the reads %d %v", audits, err)
	}

	// the detail names the state of each body
	code, d := call(t, e, "GET", "/v1/journal/runs/"+id, "kestra-token", nil)
	if code != http.StatusOK {
		t.Fatalf("detail %d %v", code, d)
	}
	states := map[float64]string{}
	for _, s := range d["steps"].([]any) {
		m := s.(map[string]any)
		states[m["seq"].(float64)] = m["body"].(string)
	}
	if states[float64(stored)] != "stored" || states[float64(expired)] != "expired" || states[float64(none)] != "none" {
		t.Fatalf("states in the detail %v", states)
	}

	for _, p := range []string{body(9999), fmt.Sprintf("/v1/journal/runs/%s/steps/x/body", id),
		"/v1/journal/runs/00000000-0000-0000-0000-000000000000/steps/1/body", "/v1/journal/runs/nope/steps/1/body"} {
		if code, doc := call(t, e, "GET", p, "kestra-token", nil); code != http.StatusNotFound || doc["code"] != "not_found" {
			t.Fatalf("%s: %d %v", p, code, doc)
		}
	}
	if code, _ := call(t, e, "GET", body(stored), "cli-token", nil); code != http.StatusForbidden {
		t.Fatalf("outside the platform %d", code)
	}
}

// The context of a model call and the neighbors of a run go through their routes; the context of a
// step that is not a model call is 409 not_model_call.
func TestJournalContextRoutes(t *testing.T) {
	e, _ := journalEnv(t, journal.Options{})
	ctx := tenant.Background()
	_, out := call(t, e, "POST", "/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", "kestra-token",
		map[string]any{"labels": map[string]string{"n": "1"}})
	id := out["runs"].([]any)[0].(map[string]any)["run_id"].(string)
	waitStatus(t, e, id)

	var callSeq, stage int64
	if err := e.pool.QueryRow(ctx, `SELECT min(seq) FILTER (WHERE kind = 'model_call'), min(seq) FILTER (WHERE kind = 'stage')
		FROM run_steps WHERE run_id = $1`, id).Scan(&callSeq, &stage); err != nil {
		t.Fatal(err)
	}
	path := func(seq int64) string { return fmt.Sprintf("/v1/journal/runs/%s/steps/%d/context", id, seq) }
	code, c := call(t, e, "GET", path(callSeq), "kestra-token", nil)
	if code != http.StatusOK || c["partial"] != true || len(c["calls"].([]any)) == 0 {
		t.Fatalf("context %d %v", code, c)
	}
	// what was gathered is shown as the model saw it, though the run keeps the numbers alone; without the body it says so
	if _, err := e.pool.Exec(ctx, `UPDATE runs SET input = '{"gathered":{"logs":{"count":1,"complete":true}}}' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO run_step_bodies (run_id, seq, input) VALUES ($1, $2, '[{"ref":"run.input"}]') ON CONFLICT DO NOTHING`, id, callSeq); err != nil {
		t.Fatal(err)
	}
	seen := func() string {
		_, c := call(t, e, "GET", path(callSeq), "kestra-token", nil)
		in, _ := c["input"].(string)
		return strings.ReplaceAll(in, " ", "")
	}
	if in := seen(); !strings.Contains(in, `"items":"notkept"`) {
		t.Errorf("without the body: %s", in)
	}
	var step int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO run_steps (run_id, state, attempt, entry, kind, parent_seq, status, name, started_at, finished_at)
		VALUES ($1, 'preparing', 1, 1, 'gather', $2, 'ok', 'logs', now(), now()) RETURNING seq`, id, stage).Scan(&step); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO run_step_bodies (run_id, seq, output) VALUES ($1, $2, '{"items":[{"line":"diskfull"}],"count":1,"complete":true}')`, id, step); err != nil {
		t.Fatal(err)
	}
	if in := seen(); !strings.Contains(in, `"items":[{"line":"diskfull"}]`) {
		t.Errorf("with the body: %s", in)
	}
	if code, c = call(t, e, "GET", path(stage), "kestra-token", nil); code != http.StatusConflict || c["code"] != "not_model_call" {
		t.Fatalf("context of a stage %d %v", code, c)
	}
	code, n := call(t, e, "GET", "/v1/journal/runs/"+id+"/neighbors", "kestra-token", nil)
	if code != http.StatusOK || n["before"] == nil || n["after"] == nil {
		t.Fatalf("neighbors %d %v", code, n)
	}
}
