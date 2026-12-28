package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/trial"
)

type noDraft struct{}

func (noDraft) DraftPackage(context.Context, string) (run.Draft, error) { return run.Draft{}, nil }

// Who writes a package learns what a function of the catalog takes and what its answer looks like before there is a
// package: on the connection of the draft, by the agreement of its owner, and never a value.
func TestTrialReads(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	alice := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	draft := accesses.SystemTarget{Object: uuid.New(), Owner: e.alice, System: "tracker", Functions: []string{"list_projects", "get_issue", "assign_issue"}}
	r := &trial.Runner{Drafts: noDraft{}, Systems: e.guard, Live: e.live.Snapshot}
	read := func(owner uuid.UUID, function string) trial.Read {
		t.Helper()
		raw, err := r.Read(ctx, draft.Object.String(), owner, function, nil)
		if err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		for _, never := range []string{"OPS", "printer", "anna", "MARK", e.srv.URL} {
			if strings.Contains(string(raw), never) {
				t.Errorf("%s tells %q: %s", function, never, raw)
			}
		}
		var out trial.Read
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := read(e.alice, "tracker.list_projects"); out.Outcome != "denied" || out.Shape != nil {
		t.Errorf("not connected: %+v", out)
	}
	if _, err := e.systems.Enter(ctx, alice, e.alice, draft, "", map[string]string{"key": annaKey}); err != nil {
		t.Fatal(err)
	}
	if out := read(e.alice, "tracker.list_projects"); out.Outcome != "denied" || !strings.Contains(out.Why, "has not agreed") {
		t.Errorf("without the word of the owner: %+v", out)
	}
	it, err := e.systems.Item(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.systems.Agree(ctx, alice, draft, it.Digest, map[string]accesses.Choice{"list_projects": {}, "get_issue": {}, "assign_issue": {}}); err != nil {
		t.Fatal(err)
	}
	out := read(e.alice, "tracker.list_projects")
	if out.Outcome != "ok" || len(out.Lists) != 1 || out.Lists[0] != (trial.List{Path: "$[*]", Count: 2}) || !strings.Contains(string(out.Shape), `"key":{"type":"string"}`) {
		t.Errorf("a list: %+v %s", out, out.Shape)
	}
	if out := read(e.alice, "tracker.get_issue"); out.Outcome != "ok" || !strings.Contains(string(out.Arguments), "issue_key") || len(out.Lists) != 0 {
		t.Errorf("what it takes: %+v %s", out, out.Arguments)
	}
	if out := read(e.alice, "tracker.assign_issue"); out.Outcome != "denied" || out.Shape != nil {
		t.Errorf("a change: %+v", out)
	}
	if out := read(e.bob, "tracker.list_projects"); out.Outcome != "denied" {
		t.Errorf("another person: %+v", out)
	}
	if out := read(e.alice, "elsewhere.list"); out.Outcome != "denied" {
		t.Errorf("no system: %+v", out)
	}
	e.srv.SetMode("off")
	if out := read(e.alice, "tracker.list_projects"); out.Outcome != "unavailable" {
		t.Errorf("away: %+v", out)
	}
}
