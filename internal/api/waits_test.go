package api_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The list of waits shows a caller a wait exactly when an answer of his to it is not turned away by
// his rights (spec 012, FR-021, T021): the oracle is POST /v1/waits/{id}/resolve with a rejection for
// every pair of a caller and a wait, the wait opened again after each. One exception, as the plan
// says: the initiator of a run whose scenario wants a distinct approver may reject it but does not
// see it. What a publication checks in its content and 409s of the state are not the list's.
func TestWaitsMatchResolve(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	acc := map[string]uuid.UUID{}
	people := map[string]string{}
	for _, p := range []string{"john", "carol", "dave", "ivan", "jane"} {
		acc[p] = testdb.Account(t, pool, "https://idp.example", "sub-"+p, p)
		people[p] = testdb.Session(t, pool, acc[p])
	}
	act := run.Scenario{Name: "act", Description: "acts on the object", Level: 1, ModelClass: "c", Autonomy: "act", Action: "jira.create_issue"}
	all := run.Scenario{Name: "all", Level: 1, ModelClass: "c", Autonomy: "act", Action: "jira.create_issue",
		Approval: &run.Approval{Approvers: []string{"owner", "member"}, DistinctApprover: true}}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"act": act, "all": all}})
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "w-demo", Team: "t", OwnerID: acc["john"]}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	// an object of john's agent: carol and ivan are owners on it, dave a member
	obj := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by, title, stage)
		SELECT $1, 'w-demo', 'c', 'k', id, 'john', 'Report', 'draft' FROM agent_versions WHERE agent = 'w-demo'`, obj); err != nil {
		t.Fatal(err)
	}
	for p, role := range map[string]string{"carol": "owner", "ivan": "owner", "dave": "member"} {
		if _, err := pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, $2, $3, 'test', $4)`,
			obj, p, role, acc[p]); err != nil {
			t.Fatal(err)
		}
	}
	// three waits: act on the object, all on the object started by ivan, act without an object
	open := func(scenario string, object *uuid.UUID, initiator string) string {
		t.Helper()
		var wait string
		env := `{}`
		if initiator != "" {
			env = `{"initiator": {"name": "` + initiator + `", "account": "` + acc[initiator].String() + `"}}`
		}
		if err := pool.QueryRow(ctx, `
			WITH r AS (INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at, object_id)
			           SELECT gen_random_uuid(), v.id, 'w-demo', $1, 'c', $2::jsonb, 'approving', now(), $3
			           FROM agent_versions v WHERE v.agent = 'w-demo' RETURNING id),
			     d AS (INSERT INTO drafts (id, run_id, action, fingerprint, initiator)
			           SELECT gen_random_uuid(), r.id, '{}', 'fp', $4 FROM r RETURNING id, run_id)
			INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state)
			SELECT gen_random_uuid(), d.run_id, 'approval', d.id, now() + interval '1 day', 'cancel', 'open' FROM d
			RETURNING id::text`, scenario, env, object, initiator).Scan(&wait); err != nil {
			t.Fatal(err)
		}
		return wait
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET alias = 'Writer', color = 'violet' WHERE name = 'w-demo'`); err != nil {
		t.Fatal(err)
	}
	waits := map[string]string{"act on the object": open("act", &obj, ""), "all by ivan": open("all", &obj, "ivan"), "act without an object": open("act", nil, "")}

	// the engine answers but does not run: a rejected run stays where the test puts it back
	drv, _, _, _ := stub.Set(&stub.Model{})
	eng, err := run.New(pool, drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	s := &api.Server{Pool: pool, Engine: eng, Tokens: map[string]string{"platform-token": "ops", "carol-ci-token": "carol-ci"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default(), OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(s.StopStreams)
	e := env{srv: srv, pool: pool, s: s, people: people}
	// carol's token of CI acts as carol
	if _, err := pool.Exec(ctx, `INSERT INTO api_token_owners (name, account_id, bound_by) VALUES ('carol-ci', $1, $1)`, acc["carol"]); err != nil {
		t.Fatal(err)
	}

	callers := []string{"john", "carol", "dave", "ivan", "jane", "platform-token", "carol-ci-token"}
	for _, who := range callers {
		code, out := call(t, e, "GET", "/v1/waits", who, nil)
		if code != http.StatusOK {
			t.Fatalf("%s: GET /v1/waits %d %v", who, code, out)
		}
		listed := map[string]map[string]any{}
		for _, w := range out["waits"].([]any) {
			row := w.(map[string]any)
			listed[row["id"].(string)] = row
		}
		// by hand, so the oracle is not the only judge: owner and platform all three; carol (owner on the
		// object) both on it; dave (member) only the one that lets members; ivan not his own; jane none
		if n := map[string]int{"john": 3, "platform-token": 3, "carol": 2, "carol-ci-token": 2, "dave": 1, "ivan": 1, "jane": 0}[who]; len(listed) != n {
			t.Errorf("%s sees %d waits, want %d", who, len(listed), n)
		}
		if int(out["total"].(float64)) != len(listed) {
			t.Errorf("%s: total %v, rows %d", who, out["total"], len(listed))
		}
		for what, id := range waits {
			code, body := call(t, e, "POST", "/v1/waits/"+id+"/resolve", who, map[string]any{"decision": "reject"})
			may := code == http.StatusOK
			if code != http.StatusOK && code != http.StatusNotFound && code != http.StatusForbidden {
				t.Fatalf("%s rejects %s: %d %v", who, what, code, body)
			}
			if _, err := pool.Exec(ctx, `UPDATE waits SET state = 'open', resolved_by = '', resolved_at = NULL WHERE id = $1;`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE runs SET state = 'approving', status = '' WHERE id = (SELECT run_id FROM waits WHERE id = $1)`, id); err != nil {
				t.Fatal(err)
			}
			want := may && !(who == "ivan" && what == "all by ivan")
			if _, ok := listed[id]; ok != want {
				t.Errorf("%s, %s: listed %v, may answer %v (%d)", who, what, ok, may, code)
			}
		}
		// what a row says: why the caller may answer, the words of the package, the object
		if row := listed[waits["act on the object"]]; row != nil {
			wantAs := map[string]string{"john": "owner", "platform-token": "platform"}[who]
			if wantAs == "" {
				wantAs = "member"
			}
			obj, _ := row["object"].(map[string]any)
			if row["as"] != wantAs || row["kind"] != "action" || row["label"] != "acts on the object" || row["scenario"] != "act" ||
				obj["title"] != "Report" || obj["stage"] != "draft" || (wantAs == "member") != (row["run_id"] == nil) ||
				(wantAs == "member") != (row["agent"].(map[string]any)["alias"] == nil) {
				t.Errorf("%s: the row %v", who, row)
			}
		}
	}
	// one agent: its own waits; an agent the caller does not see: none
	if _, out := call(t, e, "GET", "/v1/waits?agent=w-demo", "john", nil); len(out["waits"].([]any)) != 3 {
		t.Errorf("john's waits of w-demo: %v", out)
	}
	if _, out := call(t, e, "GET", "/v1/waits?agent=other", "john", nil); len(out["waits"].([]any)) != 0 {
		t.Errorf("waits of another agent: %v", out)
	}
	// pages: next leads on from the last wait of a page, total counts from there, the last page has no next
	limit := run.WaitsLimit
	run.WaitsLimit = 2
	defer func() { run.WaitsLimit = limit }()
	_, first := call(t, e, "GET", "/v1/waits?agent=w-demo", "john", nil)
	next, _ := first["next"].(string)
	if len(first["waits"].([]any)) != 2 || first["total"] != 3.0 || next != first["waits"].([]any)[1].(map[string]any)["id"] {
		t.Fatalf("the first page: %v", first)
	}
	_, second := call(t, e, "GET", "/v1/waits?agent=w-demo&after="+next, "john", nil)
	if len(second["waits"].([]any)) != 1 || second["total"] != 1.0 || second["next"] != nil {
		t.Errorf("the second page: %v", second)
	}
	if code, _ := call(t, e, "GET", "/v1/waits?after=x", "john", nil); code != 400 {
		t.Errorf("a bad after: %d", code)
	}
}
