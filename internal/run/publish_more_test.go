package run_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// openPublish starts the publishing transition of a new draft and returns the wait people answer.
func openPublish(t *testing.T, eng *run.Engine, owner string, files []run.PublishFile) (run.ObjectView, string, run.WaitView) {
	t.Helper()
	obj := draftWith(t, eng, owner, files)
	runID, err := eng.StartTransition(tenant.Background(), obj.ID, "published", obj.Rev, as(owner))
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
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM agent_versions WHERE agent = $1`, agent).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func withVersion(v string) func(p, c string) string {
	return func(p, c string) string { return strings.Replace(c, "version: 1.0.0", "version: "+v, 1) }
}

// The answers around one publication: a chat cannot confirm it, a platform token confirms a draft
// whose creator has an account and a token with an owner does not, a repeated answer finds the wait closed and the version is one; the
// version names the object and its revision, the agent belongs to the creator of the draft; the same
// files through POST /v1/packages change nothing.
func TestPublishAnswers(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	files := exampleFiles(t, "ticket-triage", nil)
	obj, runID, w := openPublish(t, eng, "alice", files)

	if _, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice")); !errors.Is(err, run.ErrTransitionBusy) {
		t.Fatalf("a second publication of the draft while the first waits: %v", err)
	}
	if code := publishCode(eng.Resolve(ctx, w.ID, driver.Person{ID: "alice", Login: "alice"}, w.Fingerprint, true)); code != "chat_refused" {
		t.Fatalf("an approval from a chat: %q", code)
	}
	if code := publishCode(eng.CheckPublish(ctx, w.ID, people["bob"], false, false)); code != "not_publisher" {
		t.Fatalf("a token with an owner confirms a publication: %q", code)
	}
	if err := eng.CheckPublish(ctx, w.ID, uuid.Nil, true, false); err != nil {
		t.Fatalf("a platform token on a draft with a creator: %v", err)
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
	if owner := ownerOf(t, pool, "ticket-triage"); owner != people["alice"] {
		t.Fatalf("the owner of a new agent is the creator of the draft, not who confirmed: %s", owner)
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
	l, problems, err := publish.FromFS(tenant.Background(), fsys, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatalf("load: %v %v", err, problems)
	}
	m := l.Package.Agent.Metadata
	if _, err := registry.ApplySource(ctx, pool, registry.Agent{Name: m.Name, Team: m.Team}, m.Version, "api", l.Source, l.Stored); err != nil {
		t.Fatalf("the same archive again: %v", err)
	}
	if n := versions(t, pool, "ticket-triage"); n != 1 {
		t.Fatalf("versions after the same archive: %d", n)
	}
}

func ownerOf(t *testing.T, pool *pgxpool.Pool, agent string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(tenant.Background(), `SELECT owner_id FROM agents WHERE name = $1`, agent).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Whose a name is: the owner publishes the next version from the object the current one came from, not
// from another of theirs (it would take away what it has not read); someone else's draft is refused when the transition is asked for (name_taken, the owner not named); a draft
// without an account of its creator is confirmed by the platform only, publishes over any agent
// without changing its owner, and a new agent of it belongs to who confirmed.
func TestPublishOwner(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	_, r1, w1 := openPublish(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	if err := eng.ResolveAsOwner(ctx, w1.ID, as("alice"), w1.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, r1); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, r1))
	}

	own := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", withVersion("1.1.0")))
	if _, err := eng.StartTransition(ctx, own.ID, "published", own.Rev, as("alice")); publishCode(err) != "base_changed" {
		t.Fatalf("a next version from another object of the owner: %v", err)
	}
	other := draftWith(t, eng, "bob", exampleFiles(t, "ticket-triage", withVersion("1.2.0")))
	_, err := eng.StartTransition(ctx, other.ID, "published", other.Rev, as("bob"))
	if code := publishCode(err); code != "name_taken" || strings.Contains(err.Error(), "alice") {
		t.Fatalf("bob publishes over the agent of alice: %v", err)
	}

	// a draft from before accounts: no creator
	old := draftWith(t, eng, "bob", exampleFiles(t, "ticket-triage", withVersion("1.3.0")))
	if _, err := pool.Exec(ctx, `UPDATE objects SET created_account = NULL WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE agent_versions SET source_object = $1 WHERE agent = 'ticket-triage'`, old.ID); err != nil {
		t.Fatal(err)
	}
	runID, err := eng.StartTransition(ctx, old.ID, "published", old.Rev, as("bob"))
	if err != nil {
		t.Fatalf("a draft without a creator waits for the platform: %v", err)
	}
	var w run.WaitView
	if err := json.Unmarshal(waitEvent(t, eng, old.ID, "wait.opened").Data, &w); err != nil {
		t.Fatal(err)
	}
	if code := publishCode(eng.CheckPublish(ctx, w.ID, people["bob"], false, true)); code != "not_publisher" {
		t.Fatalf("bob confirms a draft without a creator: %q", code)
	}
	if code := publishCode(eng.CheckPublish(ctx, w.ID, people["dave"], true, true)); code != "" {
		t.Fatalf("the platform confirms it: %q", code)
	}
	if err := eng.ResolveAsPerson(ctx, w.ID, run.Approver{Name: "dave", Account: people["dave"], Platform: true}, w.Fingerprint, true, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	if owner := ownerOf(t, pool, "ticket-triage"); owner != people["alice"] {
		t.Fatalf("the platform published over the agent of alice and changed its owner: %s", owner)
	}

	// a new agent of a draft without a creator belongs to who confirmed it
	fresh := draftWith(t, eng, "bob", exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "name: ticket-triage", "name: ticket-triage-two", 1)
	}))
	if _, err := pool.Exec(ctx, `UPDATE objects SET created_account = NULL WHERE id = $1`, fresh.ID); err != nil {
		t.Fatal(err)
	}
	runID, err = eng.StartTransition(ctx, fresh.ID, "published", fresh.Rev, as("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(waitEvent(t, eng, fresh.ID, "wait.opened").Data, &w); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResolveAsPerson(ctx, w.ID, run.Approver{Name: "dave", Account: people["dave"], Platform: true}, w.Fingerprint, true, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	if owner := ownerOf(t, pool, "ticket-triage-two"); owner != people["dave"] {
		t.Fatalf("a new agent of a draft without a creator: owner %s, want who confirmed", owner)
	}
}

// The registry refuses at the command: an account another agent holds, an object schema the files
// would break.
func TestPublishRegistryRefusals(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	try := func(files []run.PublishFile) string {
		obj := draftWith(t, eng, "alice", files)
		_, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
		return publishCode(err)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "mail-bot", Team: "t"}, "1.0.0", "x",
		json.RawMessage(`{"agent": {"spec": {"identities": [{"system": "mail", "account": "bot"}]}}}`)); err != nil {
		t.Fatal(err)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "  tools: []\n", "  tools: []\n  identities: [{system: mail, account: bot}]\n", 1)
	})); code != "identity_taken" {
		t.Fatalf("the account of another agent: %q", code)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "ticket-triage", Team: "support", OwnerID: people["alice"]}, "0.9.0", "x",
		json.RawMessage(`{"object": {"schema": "{\"type\": \"object\", \"properties\": {\"a\": {\"type\": \"string\"}}}"}}`)); err != nil {
		t.Fatal(err)
	}
	if code := try(exampleFiles(t, "ticket-triage", nil)); code != "schema_changed" {
		t.Fatalf("files that drop the object of the agent: %q", code)
	}
}
