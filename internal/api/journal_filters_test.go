package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/journal"
)

func TestJournalFilterRoutes(t *testing.T) {
	e, _ := journalEnv(t, journal.Options{})
	var ids []string
	for i := range 3 {
		_, out := call(t, e, "POST", "/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", "kestra-token",
			map[string]any{"labels": map[string]string{"n": fmt.Sprint(i)}})
		id := out["runs"].([]any)[0].(map[string]any)["run_id"].(string)
		waitStatus(t, e, id)
		ids = append(ids, id)
	}
	code, feed := call(t, e, "GET", "/v1/journal/runs?period=1h&agent=alert-triage&limit=2", "kestra-token", nil)
	if code != http.StatusOK || len(feed["runs"].([]any)) != 2 || feed["next_cursor"] == nil {
		t.Fatalf("filtered feed %d %v", code, feed)
	}
	code, next := call(t, e, "GET", "/v1/journal/runs?period=1h&agent=alert-triage&limit=2&cursor="+feed["next_cursor"].(string), "kestra-token", nil)
	if code != http.StatusOK || len(next["runs"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatalf("next page %d %v", code, next)
	}
	if _, f := call(t, e, "GET", "/v1/journal/runs?agent!=alert-triage", "kestra-token", nil); len(f["runs"].([]any)) != 0 {
		t.Fatalf("excluded agent %v", f)
	}
	code, facets := call(t, e, "GET", "/v1/journal/facets?fields=agent,category", "kestra-token", nil)
	if code != http.StatusOK {
		t.Fatalf("facets %d %v", code, facets)
	}
	agent := facets["fields"].(map[string]any)["agent"].(map[string]any)["values"].([]any)[0].(map[string]any)
	if agent["value"] != "alert-triage" || agent["count"] != 3.0 {
		t.Fatalf("agent values %v", agent)
	}
	if _, d := call(t, e, "GET", "/v1/journal/runs/"+ids[0], "kestra-token", nil); d["run"].(map[string]any)["category"] != "undeclared" {
		t.Fatalf("category of the detail %v", d["run"])
	}
	for q, want := range map[string]string{"period=2h": "bad_window", "tz=Mars": "bad_tz", "color=red": "bad_filter", "cursor=%25%25": "bad_cursor"} {
		if code, doc := call(t, e, "GET", "/v1/journal/runs?"+q, "kestra-token", nil); code != http.StatusBadRequest || doc["code"] != want {
			t.Errorf("%s: %d %v", q, code, doc)
		}
	}
	if code, doc := call(t, e, "GET", "/v1/journal/facets", "cli-token", nil); code != http.StatusForbidden || doc["code"] != "forbidden" {
		t.Fatalf("facets outside the platform %d %v", code, doc)
	}
}
