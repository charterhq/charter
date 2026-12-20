package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// journalEnv is the API with the journal read through its own pool of a test database, and kestra
// (a system token) as the platform.
func journalEnv(t *testing.T, opt journal.Options) (env, *pgxpool.Pool) {
	t.Helper()
	e := setup(t, advise, `{"verdict":"noise"}`)
	var name string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(os.Getenv("CHARTER_TEST_DATABASE_URL"))
	u.Path = "/" + name
	jp, err := db.OpenJournal(tenant.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(jp.Close)
	e.s.Journal = journal.New(jp, opt)
	e.s.Platform = map[string]bool{"kestra": true}
	return e, jp
}

func TestJournalAccess(t *testing.T) {
	e, _ := journalEnv(t, journal.Options{})
	if code, _ := call(t, e, "GET", "/v1/journal/runs", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("without login %d", code)
	}
	// a system token outside CHARTER_PLATFORM is not the platform, unlike for /v1/status
	if code, doc := call(t, e, "GET", "/v1/journal/runs", "cli-token", nil); code != http.StatusForbidden || doc["code"] != "forbidden" {
		t.Fatalf("outside the platform %d %v", code, doc)
	}
	if code, doc := call(t, e, "GET", "/v1/journal/runs/00000000-0000-0000-0000-000000000000", "cli-token", nil); code != http.StatusForbidden {
		t.Fatalf("detail outside the platform %d %v", code, doc)
	}
	if code, _ := call(t, e, "GET", "/v1/journal/runs", "kestra-token", nil); code != http.StatusOK {
		t.Fatalf("platform %d", code)
	}
	if code, doc := call(t, e, "GET", "/v1/journal/runs/00000000-0000-0000-0000-000000000000", "kestra-token", nil); code != http.StatusNotFound || doc["code"] != "not_found" {
		t.Fatalf("no run %d %v", code, doc)
	}
	for _, l := range []string{"0", "201", "x"} {
		if code, doc := call(t, e, "GET", "/v1/journal/runs?limit="+l, "kestra-token", nil); code != http.StatusBadRequest || doc["code"] != "bad_limit" {
			t.Fatalf("limit %s: %d %v", l, code, doc)
		}
	}
}

// A journal that does not answer in time is 503 unavailable: a query past its timeout, or no free
// connection in the pool of the journal.
func TestJournalUnavailable(t *testing.T) {
	e, jp := journalEnv(t, journal.Options{AcquireTimeout: 100 * time.Millisecond, QueryTimeout: 100 * time.Millisecond})
	ctx := tenant.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE runs IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	code, doc := call(t, e, "GET", "/v1/journal/runs", "kestra-token", nil)
	_ = tx.Rollback(ctx)
	if code != http.StatusServiceUnavailable || doc["code"] != "unavailable" {
		t.Fatalf("query past its timeout: %d %v", code, doc)
	}

	var held []*pgxpool.Conn
	for range 4 {
		c, err := jp.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	code, doc = call(t, e, "GET", "/v1/journal/runs", "kestra-token", nil)
	for _, c := range held {
		c.Release()
	}
	if code != http.StatusServiceUnavailable || doc["code"] != "unavailable" {
		t.Fatalf("no free connection: %d %v", code, doc)
	}
	if code, _ := call(t, e, "GET", "/v1/journal/runs", "kestra-token", nil); code != http.StatusOK {
		t.Fatalf("after: %d", code)
	}
}

func TestJournalFeedAndDetail(t *testing.T) {
	e, _ := journalEnv(t, journal.Options{})
	ctx := tenant.Background()
	var ids []string
	for i := range 3 {
		_, out := call(t, e, "POST", "/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", "kestra-token",
			map[string]any{"labels": map[string]string{"n": fmt.Sprint(i)}})
		runs, _ := out["runs"].([]any)
		if len(runs) == 0 {
			t.Fatalf("launch %v", out)
		}
		id := runs[0].(map[string]any)["run_id"].(string)
		waitStatus(t, e, id)
		ids = append(ids, id)
	}
	_, feed := call(t, e, "GET", "/v1/journal/runs?limit=2", "kestra-token", nil)
	rows := feed["runs"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["id"] != ids[2] || rows[1].(map[string]any)["id"] != ids[1] {
		t.Fatalf("feed %v", feed)
	}
	if r := rows[0].(map[string]any); r["status"] != run.StatusOK || r["trigger"] == nil || r["duration_ms"] == nil || r["has_error"] != false {
		t.Fatalf("row %v", r)
	}
	if rows[0].(map[string]any)["category"] != "undeclared" {
		t.Fatalf("category %v", rows[0].(map[string]any)["category"])
	}

	id := ids[0]
	if _, err := e.pool.Exec(ctx, `INSERT INTO journal_events (kind, run_id, step_seq, data)
		SELECT 'usage.reconciled', run_id, seq, '{"cost": 0.5}' FROM run_steps WHERE run_id = $1 AND state = 'model' AND kind = 'stage'`, id); err != nil {
		t.Fatal(err)
	}
	code, d := call(t, e, "GET", "/v1/journal/runs/"+id, "kestra-token", nil)
	if code != http.StatusOK {
		t.Fatalf("detail %d %v", code, d)
	}
	runDoc := d["run"].(map[string]any)
	if runDoc["step_count"] != 3.0 || runDoc["version"] != "1.0.0" || d["legacy"] != false || d["wait"] != nil || d["as_of"] == nil {
		t.Fatalf("run %v legacy %v wait %v", runDoc, d["legacy"], d["wait"])
	}
	// the skills of the version the run ran on
	if sk, _ := runDoc["skills"].([]any); sk == nil || len(sk) != 0 {
		t.Fatalf("a version without skills: %v", runDoc["skills"])
	}
	if _, err := e.pool.Exec(ctx, `UPDATE agent_versions SET package = jsonb_set(package::jsonb, '{skills}',
		'[{"name":"tone","source":"","path":"skills/tone","version":"1.0.0","commit":"","digest":"abc","files":[]}]')
		WHERE id = (SELECT agent_version_id FROM runs WHERE id = $1)`, id); err != nil {
		t.Fatal(err)
	}
	_, d2 := call(t, e, "GET", "/v1/journal/runs/"+id, "kestra-token", nil)
	if sk, _ := d2["run"].(map[string]any)["skills"].([]any); len(sk) != 1 || sk[0].(map[string]any)["name"] != "tone" {
		t.Fatalf("skills %v", d2["run"].(map[string]any)["skills"])
	}
	steps := d["steps"].([]any)
	if d["steps_total"] != float64(len(steps)) || d["steps_truncated"] != false {
		t.Fatalf("steps_total %v of %d", d["steps_total"], len(steps))
	}
	var stage, callStep map[string]any
	for _, s := range steps {
		m := s.(map[string]any)
		if m["body"] != "none" && m["body"] != "stored" {
			t.Fatalf("body %v", m["body"])
		}
		switch {
		case m["kind"] == "stage" && m["state"] == "model":
			stage = m
		case m["kind"] == "model_call":
			callStep = m
		}
	}
	if stage == nil || callStep == nil || callStep["parent_seq"] != stage["seq"] || callStep["tokens_in"] != 100.0 {
		t.Fatalf("stage %v call %v", stage, callStep)
	}
	if sum := stage["sum"].(map[string]any); sum["tokens_in"] != 100.0 || sum["tokens_out"] != 20.0 {
		t.Fatalf("sum of the stage %v", sum)
	}
	evs := d["events"].([]any)
	if len(evs) != 1 || evs[0].(map[string]any)["step_seq"] != stage["seq"] {
		t.Fatalf("events %v", evs)
	}

	// since: only what changed after since − 15s
	asOf := d["as_of"].(string)
	if _, err := e.pool.Exec(ctx, `UPDATE run_steps SET updated_at = now() - interval '1 minute' WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE run_steps SET updated_at = now() WHERE run_id = $1 AND seq = $2`, id, int64(stage["seq"].(float64))); err != nil {
		t.Fatal(err)
	}
	_, d = call(t, e, "GET", "/v1/journal/runs/"+id+"?since="+url.QueryEscape(asOf), "kestra-token", nil)
	if steps := d["steps"].([]any); len(steps) != 1 || steps[0].(map[string]any)["seq"] != stage["seq"] {
		t.Fatalf("steps since %v", steps)
	}

	// a run recorded before the journal
	if _, err := e.pool.Exec(ctx, `UPDATE runs SET steps = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, d = call(t, e, "GET", "/v1/journal/runs/"+id, "kestra-token", nil); d["legacy"] != true {
		t.Fatalf("legacy %v", d["legacy"])
	}
}
