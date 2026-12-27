package run_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

func startTrial(t *testing.T, eng *run.Engine, pool *pgxpool.Pool, r run.TrialRequest) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pgx.BeginFunc(tenant.Background(), pool, func(tx pgx.Tx) (err error) {
		id, err = eng.StartTrial(tenant.Background(), tx, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func trialEnd(t *testing.T, eng *run.Engine, id uuid.UUID) run.Trial {
	t.Helper()
	var tr run.Trial
	waitFor(t, "the trial", func() bool {
		var err error
		if tr, err = eng.GetTrial(tenant.Background(), id); err != nil {
			t.Fatal(err)
		}
		return tr.State == run.TrialDone || tr.State == run.TrialFailed
	})
	return tr
}

// A trial of a live version says what the agent would do and does none of it: no call with side effects,
// no run, no message.
func TestTrialOfVersionActsNowhere(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", toolKey)
	tracker := testmcp.Start(t, testmcp.Config{Read: []string{"get_export"}, Mutating: []string{"add_comment"}, Keys: map[string]string{"s": toolKey}})
	pool, ctx := newDB(t), tenant.Background()
	stored := []byte(strings.Replace(string(chainPackage(t, true)), `"status":"shadow"`, `"status":"active"`, 1))
	id, err := registry.Apply(ctx, pool, registry.Agent{Name: "stages-demo", Team: "demo"}, "1.0.0", "deadbeef", stored)
	if err != nil {
		t.Fatal(err)
	}
	g := guardOver(t, pool, chainRegistry(tracker.URL, ", in_shadow: true"))
	eng, ch := engineWith(t, pool, &stub.Model{Outputs: []string{`{"reply":"covered"}`}}, g)
	tr := trialEnd(t, eng, startTrial(t, eng, pool, run.TrialRequest{Version: uuid.MustParse(id), Connection: "qa", Scenario: "cases", Event: true,
		Input: json.RawMessage(`{"issue":"DOC-1","text":"Login"}`)}))
	if tr.State != run.TrialDone || tr.Result == nil || len(tr.Result.Actions) != 1 || tr.Result.Problem != "" {
		t.Fatalf("%+v %+v", tr, tr.Result)
	}
	if n := tracker.Count("add_comment"); n != 0 {
		t.Errorf("%d calls that change something", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM runs WHERE scenario <> $1`, ""); n != 0 || ch.PostCount() != 0 {
		t.Errorf("%d runs, %d messages", n, ch.PostCount())
	}
}

// A trial of a draft goes on its files as they are; a draft that does not load or is named as the agent of
// someone else gets nothing of it: the trial would read with the accesses of that agent.
func TestTrialOfDraft(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", publishPackage())
	model := &stub.Model{Outputs: []string{`{"category":"billing","queue":"billing","reason":"charged twice"}`}}
	eng := startPublisherWith(t, pool, model)
	try := func(owner string, fix func(path, content string) string) run.Trial {
		t.Helper()
		obj := draftWith(t, eng, owner, exampleFiles(t, "ticket-triage", fix))
		return trialEnd(t, eng, startTrial(t, eng, pool, run.TrialRequest{Object: uuid.MustParse(obj.ID), Connection: "support", Scenario: "classify", By: people[owner],
			Input: json.RawMessage(`{"ticket":{"id":"T-1","subject":"Refund","body":"charged twice"}}`)}))
	}
	if tr := try("alice", nil); tr.State != run.TrialDone || tr.Result.Problem != "" || !strings.Contains(tr.Answer, "charged twice") {
		t.Fatalf("%+v %+v", tr, tr.Result)
	}
	if n := count(t, pool, `SELECT count(*) FROM agent_versions WHERE agent = $1`, "ticket-triage"); n != 0 {
		t.Errorf("the trial published %d versions", n)
	}
	broken := func(p, c string) string {
		if strings.HasSuffix(p, "output.schema.json") {
			return "{"
		}
		return c
	}
	if tr := try("alice", broken); tr.State != run.TrialFailed || tr.Reason != run.TrialBadPackage || tr.Detail == "" {
		t.Errorf("a draft that does not load: %+v", tr)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "ticket-triage", Team: "support"}, "0.9.0", "x", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	calls := model.CallCount()
	if tr := try("alice", nil); tr.State != run.TrialFailed || tr.Reason != run.TrialBadPackage || model.CallCount() != calls {
		t.Errorf("a draft named as the agent of another: %+v, %d calls of the model", tr, model.CallCount()-calls)
	}
}

func TestTrialRefusals(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", sre(advise, run.ConnShadow, nil))
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	v, err := run.CurrentOf(ctx, pool, "alert-triage")
	if err != nil {
		t.Fatal(err)
	}
	if tr := trialEnd(t, eng, startTrial(t, eng, pool, run.TrialRequest{Version: v.ID, Connection: "sre", Scenario: "other", Event: true, Input: json.RawMessage(`{}`)})); tr.State != run.TrialFailed || tr.Reason != run.TrialNoScenario {
		t.Errorf("no such scenario: %+v", tr)
	}
	for name, r := range map[string]run.TrialRequest{
		"neither":   {Event: true, Input: json.RawMessage(`{}`)},
		"both":      {Event: true, Object: uuid.New(), Version: v.ID, Input: json.RawMessage(`{}`)},
		"nobody":    {Version: v.ID, Input: json.RawMessage(`{}`)},
		"no input":  {Event: true, Version: v.ID},
		"no object": {Event: true, Object: uuid.New(), Input: json.RawMessage(`{}`)},
	} {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := eng.StartTrial(ctx, tx, r); return err }); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	if _, err := eng.GetTrial(ctx, uuid.New()); !errors.Is(err, run.ErrNoTrial) {
		t.Errorf("a trial that is not there: %v", err)
	}
	// one cut with its core is not running for ever
	id := startTrial(t, eng, pool, run.TrialRequest{Version: v.ID, Connection: "sre", Scenario: "other", Event: true, Input: json.RawMessage(`{}`)})
	trialEnd(t, eng, id)
	exec(t, pool, `UPDATE trials SET state = 'running', reason = '', started_at = now() - interval '1 hour' WHERE id = $1`, id)
	if tr, err := eng.GetTrial(ctx, id); err != nil || tr.State != run.TrialFailed || tr.Reason != run.TrialInterrupted {
		t.Errorf("%+v %v", tr, err)
	}
}

// A trial spends the model as a run does: runs.start refuses it, on a version and on a draft, and nothing is
// queued.
func TestTrialIsCounted(t *testing.T) {
	ctx, res := tenant.Background(), entitlementtest.NewResolver()
	eng, pool, _ := startEntitled(t, nil, res)
	v, err := run.CurrentOf(ctx, pool, "alert-triage")
	if err != nil {
		t.Fatal(err)
	}
	object := uuid.New()
	exec(t, pool, `INSERT INTO objects (id, agent, connection, key, title, agent_version_id, stage, created_by, created_account)
		VALUES ($1, 'alert-triage', 'sre', 'k', 'draft', $2, '', 'alice', $3)`, object, v.ID, people["alice"])
	res.Disable("runs.start")
	for name, r := range map[string]run.TrialRequest{"version": {Version: v.ID, Event: true, Input: json.RawMessage(`{}`)}, "draft": {Object: object, By: people["alice"], Input: json.RawMessage(`{}`)}} {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := eng.StartTrial(ctx, tx, r); return err }); !isDenied(err, "runs.start") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM trials WHERE scenario = $1`, ""); n != 0 {
		t.Errorf("%d trials are kept", n)
	}
}

// A trial shows what the functions read with the accesses of the owner: nobody else asks for one, a member of
// the draft and an administrator neither, and one that waited while the agent was handed over does not run.
func TestTrialIsOfTheOwner(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", publishPackage())
	model := &stub.Model{Outputs: []string{`{"category":"billing","queue":"billing","reason":"charged twice"}`}}
	eng := startPublisherWith(t, pool, model)
	obj := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	exec(t, pool, `UPDATE agents SET owner_id = $1 WHERE name = 'alert-triage'`, people["alice"])
	v, err := run.CurrentOf(ctx, pool, "alert-triage")
	if err != nil {
		t.Fatal(err)
	}
	input := json.RawMessage(`{"ticket":{"id":"T-1","subject":"Refund","body":"charged twice"}}`)
	draft := run.TrialRequest{Object: uuid.MustParse(obj.ID), Connection: "support", Scenario: "classify", Input: input}
	for name, r := range map[string]run.TrialRequest{"draft": draft, "version": {Version: v.ID, Input: input}} {
		r.By = people["bob"]
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := eng.StartTrial(ctx, tx, r); return err }); !errors.Is(err, run.ErrTrialNotOwner) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// handed over between the request and the start: the queue takes the job once both are written
	draft.By = people["alice"]
	var id uuid.UUID
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		if id, err = eng.StartTrial(ctx, tx, draft); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE objects SET created_account = $2 WHERE id = $1`, obj.ID, people["bob"])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if tr := trialEnd(t, eng, id); tr.State != run.TrialFailed || tr.Reason != run.TrialNotOwner || model.CallCount() != 0 {
		t.Errorf("%+v, %d calls of the model", tr, model.CallCount())
	}

	// what it went on is told apart from what the draft is now
	draft.By = people["bob"]
	tr := trialEnd(t, eng, startTrial(t, eng, pool, draft))
	now, err := eng.DraftDigest(ctx, obj.ID)
	if err != nil || tr.Digest == "" || tr.Digest != now {
		t.Fatalf("digest %q, now %q: %v", tr.Digest, now, err)
	}
	exec(t, pool, `UPDATE objects SET attrs = jsonb_set(attrs, '{files,0,content}', to_jsonb((attrs #>> '{files,0,content}') || E'\n# later\n')) WHERE id = $1`, obj.ID)
	if now, err = eng.DraftDigest(ctx, obj.ID); err != nil || tr.Digest == now {
		t.Errorf("a changed draft has the same digest: %v", err)
	}
}
