package run_test

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// Before an update whoever runs the installation hears which agents the new release holds: one with a mistake nobody
// checked for, one whose files in Git are of a form that is gone, a draft that does not load, runs over the token limit. An
// agent of an old form is not among them: it is read in the form of today. Nothing is written.
func TestCheckUpdate(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "", triage(t, "1.0.0", func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "tools: []", "tools: [{ref: tracker, functions: [add_comment]}]", 1)
		}
		return c
	}))
	report := func(limit int64) (run.UpdateReport, string) {
		t.Helper()
		r, err := run.CheckUpdate(ctx, pool, publish.ProblemsOf, limit)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		if err := r.Write(&b); err != nil {
			t.Fatal(err)
		}
		return r, b.String()
	}
	if r, text := report(0); r.Agents != 2 || !strings.Contains(text, "Nothing here stands in the way") {
		t.Fatalf("a sound installation: %+v\n%s", r, text)
	}

	aged(t, pool, scenarioFile, "  autonomy: advise\n", "  autonomy: act\n  action: tracker.add_comment\n")
	if r, text := report(0); len(r.Held)+len(r.InGit) != 0 {
		t.Errorf("an old form is read: %s", text)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE agent_versions SET git_sha = '0123456789abcdef' WHERE agent = 'ticket-triage'`)
	if r, text := report(0); len(r.InGit) != 1 || r.InGit[0].Name != "ticket-triage 1.0.0" || !strings.Contains(text, "spec.actions: actions: [{id: add_comment") {
		t.Errorf("a push of it from Git is refused: %s", text)
	}
	exec(`UPDATE agent_versions SET git_sha = 'api' WHERE agent = 'ticket-triage'`)

	// a draft with a mistake of its own, over a version with one of before
	eng := startPublisherWith(t, pool, &stub.Model{})
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	aged(t, pool, "connections/support.yml", "scenarios: [classify]", "scenarios: [classify]\n  of_before: {}")
	exec(`UPDATE objects SET state = '{"package": [{"id": "persona.md", "path": "persona.md", "deleted": true}]}' WHERE id = $1`, id)
	r, text := report(0)
	if len(r.Held) != 1 || len(r.Broken) != 1 || r.Drafts != 1 || !strings.Contains(strings.Join(r.Held[0].Problems, " "), "of_before") ||
		strings.Contains(strings.Join(r.Broken[0].Problems, " "), "of_before") || !strings.Contains(text, "ticket-triage, its draft\n    - ") {
		t.Errorf("%+v\n%s", r, text)
	}

	// the limit is of the version of today, 8000, or of the installation
	for i, n := range []int{100, 5000, 9000} {
		said, _, err := eng.Accept(ctx, "ticket-triage", "classify", run.Envelope{DeliveryID: string(rune('a' + i)), Trigger: run.Trigger{Type: "event", Source: "tickets"},
			Connection: "support", Payload: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, said)
		exec(`UPDATE runs SET tokens_in = $2, tokens_out = 0 WHERE id = $1`, said, n)
	}
	r, text = report(0)
	if len(r.Limits) != 1 || r.Limits[0] != (run.TokenUse{Name: "ticket-triage 1.0.0", Limit: 8000, Runs: 3, Over: 1, Near: 2, Median: 5000, Most: 9000}) ||
		!strings.Contains(text, "ticket-triage 1.0.0: limit 8000, 1 of 3 runs over it") {
		t.Errorf("%+v\n%s", r.Limits, text)
	}
	if r, _ := report(1000); len(r.Limits) != 1 || r.Limits[0].Limit != 1000 || r.Limits[0].Over != 2 {
		t.Errorf("the limit of the installation: %+v", r.Limits)
	}
}
