package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// Story 5: the owner of an agent that starts by events tries it on a case of its evaluation set. The answer
// and the checks of code come back, no run is made; an administrator sees the cases and nothing of the
// result, someone else sees no agent.
func TestExamples(t *testing.T) {
	e, _ := setupObjects(t, `{"category":"billing","queue":"billing","reason":"charged twice"}`)
	ctx := tenant.Background()
	l, problems, err := publish.FromFS(ctx, os.DirFS("../../examples/ticket-triage"), nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatalf("%v %v", problems, err)
	}
	var alice uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'alice'`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	m := l.Package.Agent.Metadata
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: alice}, m.Version, "", l.Source, l.Stored,
			registry.Origin{Files: l.Files, PublishedBy: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	base := "/v1/agents/ticket-triage"
	first := func(token string) (int, bool, map[string]any) {
		t.Helper()
		code, out := call(t, e, "GET", base+"/examples", token, nil)
		items, _ := out["items"].([]any)
		if len(items) == 0 {
			return code, false, nil
		}
		can, _ := out["can_try"].(bool)
		for _, x := range items {
			if m := x.(map[string]any); m["case"] == "refund" {
				return code, can, m
			}
		}
		return code, can, nil
	}
	code, can, ex := first("alice-token")
	if code != http.StatusOK || !can || ex == nil || ex["scenario"] != "classify" || ex["last"] != nil || ex["unfit"] != nil || len(ex["expects"].([]any)) != 4 {
		t.Fatalf("the cases: %d %v %v", code, can, ex)
	}
	if ex["expects"].([]any)[0].(map[string]any)["pass"] != nil {
		t.Fatalf("a check answered before anything was tried: %v", ex)
	}

	try := map[string]any{"scenario": "classify", "case": "refund"}
	for who, want := range map[string]int{"bob-token": http.StatusNotFound, "platform-token": http.StatusForbidden} {
		if code, out := call(t, e, "POST", base+"/trials", who, try); code != want {
			t.Errorf("a trial as %s: %d %v", who, code, out)
		}
	}
	if code, _ := call(t, e, "POST", base+"/trials", "alice-token", map[string]any{"scenario": "classify", "case": "none"}); code != http.StatusNotFound {
		t.Errorf("a case that is not there: %d", code)
	}
	code, out := call(t, e, "POST", base+"/trials", "alice-token", try)
	if code != http.StatusAccepted {
		t.Fatalf("a trial: %d %v", code, out)
	}
	id := out["id"].(string)
	var tr map[string]any
	waitUntil(t, "the end of the trial", func() bool {
		_, tr = call(t, e, "GET", "/v1/trials/"+id, "alice-token", nil)
		return tr["state"] == run.TrialDone || tr["state"] == run.TrialFailed
	})
	if tr["state"] != run.TrialDone || tr["case"] != "refund" {
		t.Fatalf("the trial: %v", tr)
	}
	for _, who := range []string{"bob-token", "platform-token"} {
		if code, _ := call(t, e, "GET", "/v1/trials/"+id, who, nil); code != http.StatusNotFound {
			t.Errorf("the trial as %s: %d", who, code)
		}
	}

	_, _, ex = first("alice-token")
	last, _ := ex["last"].(map[string]any)
	pass, open := 0, 0
	for _, x := range ex["expects"].([]any) {
		switch x.(map[string]any)["pass"] {
		case true:
			pass++
		case nil:
			open++
		}
	}
	if last["id"] != id || pass != 3 || open != 1 {
		b, _ := json.Marshal(ex)
		t.Fatalf("the result beside the case: %s", b)
	}
	if code, can, ex := first("platform-token"); code != http.StatusOK || can || ex["last"] != nil {
		t.Errorf("an administrator: %d %v %v", code, can, ex)
	}
	if code, _, _ := first("bob-token"); code != http.StatusNotFound {
		t.Errorf("bob: %d", code)
	}
	var runs int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM runs`).Scan(&runs); err != nil || runs != 0 || e.ch.PostCalls() != 0 {
		t.Errorf("%d runs, %d messages, %v", runs, e.ch.PostCalls(), err)
	}
}
