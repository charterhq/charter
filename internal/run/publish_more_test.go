package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// openPublish starts the publishing transition of a new draft and returns the wait people answer.
func openPublish(t *testing.T, eng *run.Engine, owner string, files []run.PublishFile) (run.ObjectView, string, run.WaitView) {
	t.Helper()
	obj := draftWith(t, eng, owner, files)
	runID, err := eng.StartTransition(context.Background(), obj.ID, "published", obj.Rev, owner)
	if err != nil {
		t.Fatal(err)
	}
	var w run.WaitView
	if err := json.Unmarshal(waitEvent(t, eng, obj.ID, "wait.opened").Data, &w); err != nil {
		t.Fatal(err)
	}
	return obj, runID, w
}

func versions(t *testing.T, pool *pgxpool.Pool, agent string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM agent_versions WHERE agent = $1`, agent).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func withVersion(v string) func(p, c string) string {
	return func(p, c string) string { return strings.Replace(c, "version: 1.0.0", "version: "+v, 1) }
}

// The answers around one publication: a chat cannot confirm it, a token of the core confirms only as
// a publisher, a repeated answer finds the wait closed and the version is one; the version names the
// object and its revision; the same files through POST /v1/packages change nothing.
func TestPublishAnswers(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := context.Background()
	files := exampleFiles(t, "ticket-triage", nil)
	obj, runID, w := openPublish(t, eng, "alice", files)

	if _, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, "alice"); !errors.Is(err, run.ErrTransitionBusy) {
		t.Fatalf("a second publication of the draft while the first waits: %v", err)
	}
	if code := publishCode(eng.Resolve(ctx, w.ID, "alice", w.Fingerprint, true)); code != "chat_refused" {
		t.Fatalf("an approval from a chat: %q", code)
	}
	if code := publishCode(eng.CheckPublisher(ctx, w.ID, "ci", false, true)); code != "not_publisher" {
		t.Fatalf("a token of the core not in CHARTER_PUBLISHERS: %q", code)
	}
	if err := eng.CheckPublisher(ctx, w.ID, "ci", true, true); err != nil {
		t.Fatalf("a token of the core in CHARTER_PUBLISHERS: %v", err)
	}
	if err := eng.ResolveAsSystem(ctx, w.ID, "ci", w.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	if err := eng.ResolveAsSystem(ctx, w.ID, "ci", w.Fingerprint, true); !errors.Is(err, run.ErrWaitClosed) {
		t.Fatalf("a repeated approval: %v", err)
	}
	if n := versions(t, pool, "ticket-triage"); n != 1 {
		t.Fatalf("versions after a repeated approval: %d", n)
	}
	var sha, rev string
	if err := pool.QueryRow(ctx, `SELECT v.git_sha, o.rev::text FROM agent_versions v JOIN objects o ON o.id = v.source_object
		WHERE v.agent = 'ticket-triage'`).Scan(&sha, &rev); err != nil {
		t.Fatal(err)
	}
	if sha != "object:"+obj.ID+"@"+rev {
		t.Fatalf("git_sha %q, object %s rev %s", sha, obj.ID, rev)
	}

	// the same files through POST /v1/packages: the version is there already
	fsys, err := publish.Files(files)
	if err != nil {
		t.Fatal(err)
	}
	l, problems, err := publish.FromFS(context.Background(), fsys, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatalf("load: %v %v", err, problems)
	}
	m := l.Package.Agent.Metadata
	if _, err := registry.ApplySource(ctx, pool, registry.Agent{Name: m.Name, Team: m.Team, Owner: m.Owner}, m.Version, "api", l.Source, l.Stored); err != nil {
		t.Fatalf("the same archive again: %v", err)
	}
	if n := versions(t, pool, "ticket-triage"); n != 1 {
		t.Fatalf("versions after the same archive: %d", n)
	}
}

// Over an existing agent the summary warns when its current version comes from someone else's line of
// drafts; an owner added to the draft of the current version later publishes the next one.
func TestPublishLine(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := context.Background()
	first, r1, w1 := openPublish(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	if err := eng.ResolveAsOwner(ctx, w1.ID, "alice", w1.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, r1); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, r1))
	}

	_, _, own := openPublish(t, eng, "alice", exampleFiles(t, "ticket-triage", withVersion("1.1.0")))
	if own.Summary == nil || own.Summary.New || own.Summary.Overwrites != "" {
		t.Fatalf("a next version from a draft of the same owner: %+v", own.Summary)
	}
	_, _, other := openPublish(t, eng, "bob", exampleFiles(t, "ticket-triage", withVersion("1.2.0")))
	if other.Summary == nil || other.Summary.Overwrites != "ticket-triage" {
		t.Fatalf("a next version from someone else's draft: %+v", other.Summary)
	}

	if code := publishCode(eng.CheckPublisher(ctx, other.ID, "carol", true, false)); code != "name_taken" {
		t.Fatalf("carol before she owns the draft: %q", code)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by) VALUES ($1, 'carol', 'owner', 'alice')`, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := eng.CheckPublisher(ctx, other.ID, "carol", true, false); err != nil {
		t.Fatalf("an owner added to the draft of the current version later: %v", err)
	}
}

// The registry refuses at the command: an account another agent holds, an object schema the files
// would break.
func TestPublishRegistryRefusals(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := context.Background()
	try := func(files []run.PublishFile) string {
		obj := draftWith(t, eng, "alice", files)
		_, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, "alice")
		return publishCode(err)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "mail-bot", Team: "t", Owner: "o"}, "1.0.0", "x",
		json.RawMessage(`{"agent": {"spec": {"identities": [{"system": "mail", "account": "bot"}]}}}`)); err != nil {
		t.Fatal(err)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "  tools: []\n", "  tools: []\n  identities: [{system: mail, account: bot}]\n", 1)
	})); code != "identity_taken" {
		t.Fatalf("the account of another agent: %q", code)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "ticket-triage", Team: "support", Owner: "o"}, "0.9.0", "x",
		json.RawMessage(`{"object": {"schema": "{\"type\": \"object\", \"properties\": {\"a\": {\"type\": \"string\"}}}"}}`)); err != nil {
		t.Fatal(err)
	}
	if code := try(exampleFiles(t, "ticket-triage", nil)); code != "schema_changed" {
		t.Fatalf("files that drop the object of the agent: %q", code)
	}
}
