package run_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The draft of a published agent is tried as it is: before any change it is the base, whatever the template
// of the publication makes of an empty state. A second press gives the trial under way, and a change of the
// draft makes the last result old.
func TestDraftExamples(t *testing.T) {
	pool := newDB(t)
	p := writerPackage()
	strict := `{"files": {{json .state.package}}}` // fails without the field, as the one of examples/builder does
	p.Object.Transitions[0].Params = strict
	applyPackage(t, pool, "1.0.0", p)
	files := triage(t, "1.0.0", nil)
	upload(t, pool, "alice", "", files)
	eng := startPublisherWith(t, pool, &stub.Model{Outputs: []string{`{"category":"billing","queue":"billing","reason":"charged twice"}`}})
	ctx := tenant.Background()
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	x, err := eng.DraftExamples(ctx, id)
	if err != nil || len(x.Files) != len(files) || x.Owner != people["alice"] || x.Digest == "" {
		t.Fatalf("an untouched draft: %d files of %d, %v", len(x.Files), len(files), err)
	}

	req := run.TrialRequest{Object: uuid.MustParse(id), Connection: "support", Scenario: "classify", Case: "refund", By: people["alice"],
		Input: []byte(`{"ticket":{"id":"T-1","subject":"Refund","body":"twice"}}`)}
	tr, err := eng.TryCase(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := trialEnd(t, eng, tr); got.State != run.TrialDone || got.Case != "refund" || got.Digest != x.Digest {
		t.Fatalf("the trial: %+v", got)
	}
	last, err := eng.LastTrials(ctx, x)
	if err != nil || last[[2]string{"classify", "refund"}].ID != tr {
		t.Fatalf("the last ones: %v %v", last, err)
	}
	// one under way is not started twice
	if _, err := pool.Exec(ctx, `UPDATE trials SET state = 'running', started_at = now() WHERE id = $1`, tr); err != nil {
		t.Fatal(err)
	}
	if again, err := eng.TryCase(ctx, req); err != nil || again != tr {
		t.Fatalf("a second press: %s, want %s, %v", again, tr, err)
	}

	o, err := eng.GetObject(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(files, func(f run.PublishFile) bool { return strings.HasSuffix(f.Path, "instructions.md") })
	if _, err := pool.Exec(ctx, `UPDATE objects SET state = jsonb_build_object('package', jsonb_build_array(jsonb_build_object('id', $2::text, 'path', $2::text, 'content', 'Shorter.'))) WHERE id = $1`,
		o.ID, files[i].Path); err != nil {
		t.Fatal(err)
	}
	if y, err := eng.DraftExamples(ctx, id); err != nil || y.Digest == x.Digest {
		t.Fatalf("a changed draft has the digest of the old one, %v", err)
	}
}
