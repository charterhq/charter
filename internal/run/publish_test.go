package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// publishPackage is the builder package with a transition that publishes the files of the object;
// the files come from the object's attributes so the test needs no schema of a package field.
func publishPackage() run.Package {
	p := builderPackage()
	params := `{"files": {{json .attrs.files}}}`
	p.Object.Stages = []run.Stage{{ID: "request", Title: "Request"}, {ID: "published", Title: "Published"}}
	p.Object.Transitions = []run.TransitionView{{From: "request", To: "published", Approvers: []string{"owner"},
		Action: run.ActionPublish, Params: params}}
	p.Scenarios[run.TransitionPrefix+"published"] = run.Scenario{
		Name: run.TransitionPrefix + "published", Level: 2, Autonomy: "act", Action: run.ActionPublish, Memory: "object",
		Approval:   &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel", Approvers: []string{"owner"}},
		Transition: &run.Transition{From: "request", To: "published", ResultArtifacts: ".artifacts", Params: params, Outcome: "published"},
		Outcomes:   []run.Outcome{{ID: "published", Label: "Published", Polarity: "positive"}},
	}
	return p
}

// exampleFiles reads a package of examples/ as files of an object, edited by fix.
func exampleFiles(t *testing.T, dir string, fix func(path, content string) string) []run.PublishFile {
	t.Helper()
	fsys := os.DirFS("../../examples/" + dir)
	var out []run.PublishFile
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		c := string(b)
		if fix != nil {
			c = fix(p, c)
		}
		out = append(out, run.PublishFile{Path: p, Content: c})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func startPublisher(t *testing.T, pool *pgxpool.Pool) *run.Engine {
	t.Helper()
	return startPublisherWith(t, pool, &stub.Model{})
}

func startPublisherWith(t *testing.T, pool *pgxpool.Pool, model *stub.Model) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(model)
	cfg := testConfig()
	cfg.Packages = &publish.Publisher{Pool: pool, URL: "https://charter.example.com/",
		// the registry knows keyed-agent (access or a key by template); it cannot be read for broken-agent
		ToolKeys: func(_ context.Context, name string) (bool, error) {
			if name == "broken-agent" {
				return false, errors.New("store down")
			}
			return name == "keyed-agent", nil
		},
		Warnings: func(agent access.AgentKey, _ []byte) []string {
			return []string{"ref jira: no server of this installation serves it"}
		}}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng
}

func draftWith(t *testing.T, eng *run.Engine, owner string, files []run.PublishFile) run.ObjectView {
	t.Helper()
	ctx := tenant.Background()
	b, _ := json.Marshal(files)
	var attrs map[string]any
	_ = json.Unmarshal([]byte(`{"files":`+string(b)+`}`), &attrs)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "draft", attrs, as(owner))
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func publishCode(err error) string {
	var pe *run.PublishError
	if errors.As(err, &pe) {
		return pe.Code
	}
	if err != nil {
		return "other: " + err.Error()
	}
	return ""
}

// A person publishes the package an object holds: the wait shows what the package will do, the
// creator of the object confirms it and owns the new agent, the version, its artifact and the new stage are written together, the
// connections stay in shadow and the version remembers the object.
func TestPublish(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	files := exampleFiles(t, "ticket-triage", nil)
	obj := draftWith(t, eng, "alice", files)

	runID, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	opened := waitEvent(t, eng, obj.ID, "wait.opened")
	var w run.WaitView
	if err := json.Unmarshal(opened.Data, &w); err != nil {
		t.Fatal(err)
	}
	if w.Tool != run.ActionPublish || w.Summary == nil || w.Summary.Agent != "ticket-triage" || w.Summary.Version != "1.0.0" ||
		!w.Summary.New || len(w.Summary.Connections) != 1 || w.Summary.Connections[0].Declared != "shadow" || w.Summary.Connections[0].Effective != run.EffUngranted || w.Summary.ModelClass != "fast" {
		t.Fatalf("wait %+v summary %+v", w, w.Summary)
	}
	snap, _ := eng.GetObject(ctx, obj.ID)
	if len(snap.Waits) != 1 || snap.Waits[0].Summary == nil || snap.Waits[0].Summary.Agent != "ticket-triage" {
		t.Fatalf("snapshot waits %+v", snap.Waits)
	}

	if err := eng.CheckPublish(ctx, w.ID, people["alice"], false, true); err != nil {
		t.Fatalf("a new agent, the creator of the draft: %v", err)
	}
	if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	got, _ := eng.GetObject(ctx, obj.ID)
	if got.Stage != "published" || len(got.Artifacts) != 1 || got.Artifacts[0].Kind != "package" ||
		got.Artifacts[0].Ref != "ticket-triage@1.0.0" || got.Artifacts[0].URL != "https://charter.example.com/v1/agents/ticket-triage" {
		t.Fatalf("after publishing: stage %s artifacts %+v", got.Stage, got.Artifacts)
	}
	var source, by, owner string
	if err := pool.QueryRow(ctx, `
		SELECT v.source_object::text, v.published_by, o.username FROM agent_versions v JOIN agents a ON a.name = v.agent JOIN accounts o ON o.id = a.owner_id
		WHERE v.agent = 'ticket-triage' AND v.version = '1.0.0'`).Scan(&source, &by, &owner); err != nil {
		t.Fatal(err)
	}
	if source != obj.ID || by != "alice" || owner != "alice" {
		t.Fatalf("version from %s by %s, owner %s", source, by, owner)
	}
	// the files of the package are kept with the version (spec 012, T050)
	var kept int
	var hasAgent bool
	if err := pool.QueryRow(ctx, `SELECT count(*), bool_or(f.path = 'agent.yml') FROM agent_version_files f JOIN agent_versions v ON v.id = f.version_id
		WHERE v.agent = 'ticket-triage' AND v.version = '1.0.0'`).Scan(&kept, &hasAgent); err != nil || kept == 0 || !hasAgent {
		t.Fatalf("@publish kept %d files (agent.yml %v): %v", kept, hasAgent, err)
	}
	var grants int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM connection_live WHERE agent = 'ticket-triage'`).Scan(&grants)
	if grants != 0 {
		t.Fatalf("@publish granted %d connections: only the platform grants", grants)
	}
	var outcome string
	_ = pool.QueryRow(ctx, `SELECT coalesce(outcome_id, '') FROM runs WHERE id = $1`, runID).Scan(&outcome)
	if outcome != "published" {
		t.Fatalf("the result of the transition: %q", outcome)
	}
	var audits int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'package.publish' AND target = 'ticket-triage'`).Scan(&audits)
	if audits != 1 {
		t.Fatalf("audit rows %d", audits)
	}

	// the next version from another draft of the owner; the platform may confirm it too
	obj2 := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "version: 1.0.0", "version: 1.1.0", 1)
	}))
	run2, err := eng.StartTransition(ctx, obj2.ID, "published", obj2.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	opened2 := waitEvent(t, eng, obj2.ID, "wait.opened")
	var w2 run.WaitView
	_ = json.Unmarshal(opened2.Data, &w2)
	if w2.Summary == nil || w2.Summary.New {
		t.Fatalf("a next version: %+v", w2.Summary)
	}
	if err := eng.CheckPublish(ctx, w2.ID, people["carol"], true, true); err != nil {
		t.Fatalf("the platform: %v", err)
	}
	if err := eng.ResolveAsOwner(ctx, w2.ID, as("alice"), w2.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, run2); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, run2))
	}
	_ = pool.QueryRow(ctx, `SELECT o.username FROM agents a JOIN accounts o ON o.id = a.owner_id WHERE a.name = 'ticket-triage'`).Scan(&owner)
	if owner != "alice" {
		t.Fatalf("the next version must keep the owner of the agent: %s", owner)
	}
}

// What keeps a package from being published is said at the command, with a code.
func TestPublishRefusals(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	try := func(files []run.PublishFile) string {
		obj := draftWith(t, eng, "alice", files)
		_, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
		return publishCode(err)
	}
	// an active connection is published: it waits for a grant of the platform in shadow
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "status: shadow", "status: active", 1)
	})); code != "" {
		t.Fatalf("an active connection: %q", code)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "name: ticket-triage", "name: alert-triage", 1)
	})); code != "self_target" {
		t.Fatalf("the agent of the object itself: %q", code)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "name: ticket-triage", "name: keyed-agent", 1)
	})); code != "tool_key" {
		t.Fatalf("a name with a gateway key: %q", code)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "name: ticket-triage", "name: broken-agent", 1)
	})); code != "tool_key" {
		t.Fatalf("keys that cannot be checked now: %q", code)
	}
	if code := try(exampleFiles(t, "ticket-triage", func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "memory: none", "memory: sometimes", 1)
		}
		return c
	})); code != "invalid" {
		t.Fatalf("a package that does not load: %q", code)
	}
	if code := try(nil); code != "invalid" {
		t.Fatalf("no files: %q", code)
	}
	big := exampleFiles(t, "ticket-triage", nil)
	big = append(big, run.PublishFile{Path: "knowledge/big.md", Content: strings.Repeat("x", publish.MaxBytes)})
	if code := try(big); code != "too_large" {
		t.Fatalf("a package over the limit: %q", code)
	}
}

// The registry changes between the command and the action: the same version with other files is
// refused at the command, a name taken after people confirmed fails the run and keeps the stage.
func TestPublishLateRefusals(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	files := exampleFiles(t, "ticket-triage", nil)

	obj := draftWith(t, eng, "alice", files)
	runID, err := eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var w run.WaitView
	_ = json.Unmarshal(waitEvent(t, eng, obj.ID, "wait.opened").Data, &w)
	// someone else publishes ticket-triage while the wait is open
	testdb.Agent(t, pool, "ticket-triage", testdb.Account(t, pool, "https://idp.example", "sub-dave", "dave"))
	if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusFailed || !strings.Contains(runError(t, pool, runID), "name_taken") {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	if got, _ := eng.GetObject(ctx, obj.ID); got.Stage != "request" {
		t.Fatalf("a refused publication moved the stage to %s", got.Stage)
	}

	// the same version with other files is refused at the command
	if _, err := pool.Exec(ctx, `DELETE FROM agents WHERE name = 'ticket-triage'`); err != nil {
		t.Fatal(err)
	}
	first := draftWith(t, eng, "alice", files)
	r1, err := eng.StartTransition(ctx, first.ID, "published", first.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var w1 run.WaitView
	_ = json.Unmarshal(waitEvent(t, eng, first.ID, "wait.opened").Data, &w1)
	if err := eng.ResolveAsOwner(ctx, w1.ID, as("alice"), w1.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, r1); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, r1))
	}
	changed := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", func(p, c string) string {
		return strings.Replace(c, "classifies an incoming support ticket", "sorts a support ticket", 1)
	}))
	if _, err := eng.StartTransition(ctx, changed.ID, "published", changed.Rev, as("alice")); publishCode(err) != "version_changed" {
		t.Fatalf("the same version with other files: %v", err)
	}
}
