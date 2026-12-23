package run_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

const filesSchema = `{"type":"object","additionalProperties":false,"required":["work"],"properties":{
  "work":{"type":"string","title":"Work","description":"What job does the agent do?"},
  "package":{"type":"array","title":"Package","x-charter-collection":true,"x-charter-check":"package","x-charter-files":"changes",
    "items":{"type":"object","additionalProperties":false,"required":["id","path"],"properties":{
      "id":{"type":"string"},"path":{"type":"string"},"content":{"type":"string"},"deleted":{"type":"boolean"}}}}}}`

// writerPackage is an agent that changes published agents: its schema marks the files, a message opens
// the draft again after a publication.
func writerPackage() run.Package {
	p := publishPackage()
	params := `{"files": {{with index .state "package"}}{{json .}}{{else}}[]{{end}}}`
	p.Object.Schema = filesSchema
	p.Object.Transitions[0].Params = params
	p.Object.Transitions = append(p.Object.Transitions, run.TransitionView{From: "published", To: "request", On: "message", Label: "Fix"})
	sc := p.Scenarios[run.TransitionPrefix+"published"]
	sc.Transition.Params = params
	p.Scenarios[run.TransitionPrefix+"published"] = sc
	return p
}

// upload publishes a package past the core's objects, as agentctl does, and returns its files.
func upload(t *testing.T, pool *pgxpool.Pool, owner, sha string, files []run.PublishFile) map[string]string {
	t.Helper()
	ctx := tenant.Background()
	dir, out := fstest.MapFS{}, map[string]string{}
	for _, f := range files {
		dir[f.Path], out[f.Path] = &fstest.MapFile{Data: []byte(f.Content)}, f.Content
	}
	l, problems, err := publish.FromFS(ctx, dir, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatalf("the package: %v %v", problems, err)
	}
	m := l.Package.Agent.Metadata
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: people[owner]}, m.Version, sha, l.Source, l.Stored,
			registry.Origin{Files: l.Files, PublishedBy: owner})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func triage(t *testing.T, version string, fix func(path, content string) string) []run.PublishFile {
	files := exampleFiles(t, "ticket-triage", func(p, c string) string {
		if p == "agent.yml" {
			c = strings.Replace(c, "version: 1.0.0", "version: "+version, 1)
		}
		if fix != nil {
			c = fix(p, c)
		}
		return c
	})
	return append(files, run.PublishFile{Path: "assets/scheme.bin", Content: "\x00\xff\xfe scheme"})
}

func currentFiles(t *testing.T, pool *pgxpool.Pool, agent string) (string, map[string]string) {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `SELECT v.version, f.path, f.content FROM agent_version_files f JOIN agent_versions v ON v.id = f.version_id
		WHERE v.id = (SELECT id FROM agent_versions WHERE agent = $1 ORDER BY applied_at DESC LIMIT 1)`, agent)
	if err != nil {
		t.Fatal(err)
	}
	version, out := "", map[string]string{}
	for rows.Next() {
		var p string
		var b []byte
		if err := rows.Scan(&version, &p, &b); err != nil {
			t.Fatal(err)
		}
		out[p] = string(b)
	}
	return version, out
}

// differ are the paths two packages differ in.
func differ(a, b map[string]string) []string {
	out := []string{}
	for p, c := range a {
		if x, ok := b[p]; !ok || x != c {
			out = append(out, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

const instructions = "scenarios/classify/instructions.md"

func editOp(path, from, to string) string {
	b, _ := json.Marshal(map[string]any{"reply": "done", "state_ops": []map[string]string{{"op": "edit", "field": "package", "id": path, "old": from, "new": to}}})
	return string(b)
}

func say(t *testing.T, pool *pgxpool.Pool, eng *run.Engine, object, conv, text string) (string, string) {
	t.Helper()
	id, _, _, err := eng.Say(tenant.Background(), object, conv, uuid.NewString(), "alice", nil, text, run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	return waitDone(t, pool, id), runError(t, pool, id)
}

// ask asks for the publication and returns its wait, or the code of the refusal.
func ask(t *testing.T, eng *run.Engine, object string) (run.WaitView, string, string) {
	t.Helper()
	ctx := tenant.Background()
	o, err := eng.GetObject(ctx, object)
	if err != nil {
		t.Fatal(err)
	}
	id, err := eng.StartTransition(ctx, object, "published", o.Rev, as("alice"))
	if err != nil {
		return run.WaitView{}, "", publishCode(err)
	}
	var w run.WaitView
	waitFor(t, "a wait", func() bool {
		o, err := eng.GetObject(ctx, object)
		if err == nil && len(o.Waits) == 1 {
			w = o.Waits[0]
		}
		return w.ID != ""
	})
	return w, id, ""
}

func confirm(t *testing.T, pool *pgxpool.Pool, eng *run.Engine, w run.WaitView, id string) (string, string) {
	t.Helper()
	if err := eng.ResolveAsOwner(tenant.Background(), w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	return waitDone(t, pool, id), runError(t, pool, id)
}

// Story 2: an agent published by agentctl, never seen by the one who writes agents, is changed by one
// phrase. Only the file named and the number of the version differ, byte for byte; the talk goes on after
// the publication on top of it; a version from elsewhere is never written over.
func TestAgentDraft(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	const was, brief = "Return the category", "Return only the category"
	files := triage(t, "1.0.0", nil)
	i := slices.IndexFunc(files, func(f run.PublishFile) bool { return f.Path == instructions })
	files[i].Content += "\n" + was + "\n"
	before := upload(t, pool, "alice", "", files)
	model := &stub.Model{Outputs: []string{editOp(instructions, was, brief), editOp(instructions, "nowhere", "x"), editOp(instructions, "nowhere", "x"),
		editOp(instructions, "nowhere", "x"),
		editOp(instructions, brief, was+" now")}}
	eng := startPublisherWith(t, pool, model)
	ctx := tenant.Background()

	// one draft, however many ask at once
	var wg sync.WaitGroup
	ids := make([]string, 4)
	for i := range ids {
		wg.Go(func() {
			id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	if len(slices.Compact(slices.Clone(ids))) != 1 || ids[0] == "" {
		t.Fatalf("drafts %v", ids)
	}
	id := ids[0]
	d, err := eng.GetAgentDraft(ctx, id)
	if err != nil || d.Agent != "ticket-triage" || d.Base != "1.0.0" || d.Current != "1.0.0" || d.Stale || len(d.Files) != 0 || len(d.Problems) != 0 {
		t.Fatalf("a new draft: %+v %v", d, err)
	}
	if _, _, code := ask(t, eng, id); code != "no_changes" {
		t.Fatalf("a publication of nothing: %q", code)
	}

	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "answer shorter"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	// an edit that does not land says so to the model, for all its answers, and changes nothing
	if status, why := say(t, pool, eng, id, conv.ID, "and this"); status != run.StatusOK || !strings.Contains(why, "not in the file") {
		t.Fatalf("an edit past the text: %s %s", status, why)
	}
	// the words are kept, and people see that the change is not
	var text, parts string
	if err := pool.QueryRow(ctx, `SELECT text, parts::text FROM conversation_messages WHERE conversation = $1 AND role = 'agent' ORDER BY seq DESC LIMIT 1`, conv.ID).Scan(&text, &parts); err != nil ||
		!strings.Contains(text, "done") || !strings.Contains(parts, `"unsaved"`) {
		t.Fatalf("the answer without its change: %q %s %v", text, parts, err)
	}
	d, err = eng.GetAgentDraft(ctx, id)
	if err != nil || fmt.Sprint(d.Files) != "[{"+instructions+" M}]" || d.Next != "1.0.1" || len(d.Problems) != 0 {
		t.Fatalf("the draft after an edit: %+v %v", d, err)
	}
	f, err := eng.GetDraftFile(ctx, id, instructions)
	if err != nil || f.Status != "M" || f.Base == nil || *f.Base != before[instructions] || *f.Draft != strings.Replace(before[instructions], was, brief, 1) {
		t.Fatalf("the file on both sides: %+v %v", f, err)
	}
	if f, err := eng.GetDraftFile(ctx, id, "assets/scheme.bin"); err != nil || !f.Binary || f.Base != nil {
		t.Fatalf("a binary file: %+v %v", f, err)
	}
	// nothing is live yet
	if v, _ := currentFiles(t, pool, "ticket-triage"); v != "1.0.0" {
		t.Fatalf("version %s before the publication", v)
	}

	w, runID, code := ask(t, eng, id)
	if code != "" || w.Summary == nil || w.Summary.Version != "1.0.1" || w.Summary.New {
		t.Fatalf("the wait: %q %+v", code, w.Summary)
	}
	if status, why := confirm(t, pool, eng, w, runID); status != run.StatusOK {
		t.Fatalf("publication %s: %s", status, why)
	}
	version, after := currentFiles(t, pool, "ticket-triage")
	if got := differ(before, after); version != "1.0.1" || !slices.Equal(got, []string{"agent.yml", instructions}) {
		t.Fatalf("version %s differs in %v", version, got)
	}
	if after["agent.yml"] != strings.Replace(before["agent.yml"], "version: 1.0.0", "version: 1.0.1", 1) {
		t.Fatalf("agent.yml changed more than its version:\n%s", after["agent.yml"])
	}
	var owner string
	_ = pool.QueryRow(ctx, `SELECT o.username FROM agents a JOIN accounts o ON o.id = a.owner_id WHERE a.name = 'ticket-triage'`).Scan(&owner)
	if owner != "alice" {
		t.Fatalf("owner %s", owner)
	}

	// the talk goes on: a message opens the draft, its base is the version just published
	o, _ := eng.GetObject(ctx, id)
	if d, err = eng.GetAgentDraft(ctx, id); err != nil || o.Stage != "published" || d.Base != "1.0.1" || len(d.Files) != 0 || o.State["package"] != nil {
		t.Fatalf("after the publication: %+v, stage %s, state %v, %v", d, o.Stage, o.State, err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "take it back"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	if o, _ = eng.GetObject(ctx, id); o.Stage != "request" {
		t.Fatalf("a message left the stage %s", o.Stage)
	}

	// a version from elsewhere: the wait asked for before it is refused at the confirmation
	w, runID, code = ask(t, eng, id)
	if code != "" {
		t.Fatal(code)
	}
	upload(t, pool, "alice", "", triage(t, "1.0.2", func(p, c string) string {
		if p == instructions {
			return c + "\nSomeone else wrote here\n"
		}
		return c
	}))
	if status, why := confirm(t, pool, eng, w, runID); status != run.StatusFailed || !strings.Contains(why, "base_changed") {
		t.Fatalf("over a newer version: %s %s", status, why)
	}
	if _, _, code := ask(t, eng, id); code != "base_changed" {
		t.Fatalf("asked again: %q", code)
	}
	if v, _ := currentFiles(t, pool, "ticket-triage"); v != "1.0.2" {
		t.Fatalf("version %s", v)
	}

	// the move to it: both changed one file, a person decides
	if d, err = eng.RebaseDraft(ctx, id, as("alice")); err != nil || d.Base != "1.0.2" || d.Stale || !slices.Equal(d.Conflicts, []string{instructions}) {
		t.Fatalf("moved: %+v %v", d, err)
	}
	if _, _, code := ask(t, eng, id); code != "conflict" {
		t.Fatalf("with a conflict: %q", code)
	}
	if d, err = eng.ResolveDraft(ctx, id, instructions, "draft", as("alice")); err != nil || len(d.Conflicts) != 0 || len(d.Files) != 1 {
		t.Fatalf("mine: %+v %v", d, err)
	}
	if w, runID, code = ask(t, eng, id); code != "" || w.Summary.Version != "1.0.3" {
		t.Fatalf("after the decision: %q %+v", code, w.Summary)
	}
	if status, why := confirm(t, pool, eng, w, runID); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	var opened, moved int
	_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action = 'draft.open'), count(*) FILTER (WHERE action = 'draft.rebase') FROM audit_log`).Scan(&opened, &moved)
	if opened != 1 || moved != 1 {
		t.Fatalf("audit: opened %d, moved %d", opened, moved)
	}
}

// A hand on one file of a draft leaves the sources of the others: by them the core knows that a model writes
// over what it has not read.
func TestDraftSourcesStay(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	put := func(id, path string) map[string]any {
		return map[string]any{"op": "put", "field": "package", "id": id, "value": map[string]any{"path": path, "content": "Mine.\n"}}
	}
	b, _ := json.Marshal(map[string]any{"reply": "done", "state_ops": []map[string]any{put("f1", "persona.md"), put("f2", instructions)}})
	eng := startPublisherWith(t, pool, &stub.Model{Outputs: []string{string(b)}})
	ctx := tenant.Background()
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if status, why := say(t, pool, eng, id, conv.ID, "both files"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	if _, err := eng.ResetDraft(ctx, id, "persona.md", as("alice")); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM object_fields WHERE object_id = $1 AND path = 'package/f2'`, id).Scan(&left); err != nil || left != 1 {
		t.Fatalf("the source of the other file: %d %v", left, err)
	}
}

// Changes made by hand: taking the base's side of a conflict, and forgetting changes.
func TestDraftResolveAndReset(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	id, created, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil || !created {
		t.Fatal(created, err)
	}
	put := func(items ...map[string]any) {
		t.Helper()
		b, _ := json.Marshal(items)
		o, _ := eng.GetObject(ctx, id)
		if _, err := eng.EditState(ctx, id, map[string]run.FieldEdit{"package": {Value: b, Rev: o.Rev}}, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	mine := map[string]any{"id": "f1", "path": "persona.md", "content": "Mine.\n"}
	other := map[string]any{"id": "f2", "path": instructions, "content": "Classify.\n"}
	put(mine, other, map[string]any{"id": "f3", "path": "assets/scheme.bin", "deleted": true})
	d, err := eng.GetAgentDraft(ctx, id)
	if err != nil || fmt.Sprint(d.Files) != "[{assets/scheme.bin D} {persona.md M} {"+instructions+" M}]" {
		t.Fatalf("%+v %v", d, err)
	}
	upload(t, pool, "alice", "", triage(t, "1.1.0", func(p, c string) string {
		if p == "persona.md" {
			return "Theirs.\n"
		}
		return c
	}))
	if d, err = eng.RebaseDraft(ctx, id, as("alice")); err != nil || !slices.Equal(d.Conflicts, []string{"persona.md"}) || len(d.Files) != 3 {
		t.Fatalf("%+v %v", d, err)
	}
	if d, err = eng.ResolveDraft(ctx, id, "persona.md", "base", as("alice")); err != nil || len(d.Conflicts) != 0 || len(d.Files) != 2 {
		t.Fatalf("theirs: %+v %v", d, err)
	}
	if d, err = eng.ResetDraft(ctx, id, instructions, as("alice")); err != nil || fmt.Sprint(d.Files) != "[{assets/scheme.bin D}]" {
		t.Fatalf("a file forgotten: %+v %v", d, err)
	}
	if d, err = eng.ResetDraft(ctx, id, "", as("alice")); err != nil || len(d.Files) != 0 {
		t.Fatalf("all forgotten: %+v %v", d, err)
	}
	// a conflict is over too when the change is written anew
	put(mine)
	upload(t, pool, "alice", "", triage(t, "1.2.0", func(p, c string) string {
		if p == "persona.md" {
			return "Theirs again.\n"
		}
		return c
	}))
	if d, _ = eng.RebaseDraft(ctx, id, as("alice")); len(d.Conflicts) != 1 {
		t.Fatalf("%+v", d)
	}
	put(map[string]any{"id": "f1", "path": "persona.md", "content": "Theirs again, and mine.\n"})
	if d, _ = eng.GetAgentDraft(ctx, id); len(d.Conflicts) != 0 || len(d.Files) != 1 {
		t.Fatalf("written anew: %+v", d)
	}
	// who has a role on the draft is who may change the agent
	if _, err := eng.SetMembers(ctx, id, []run.Member{{Person: "alice", Role: "owner"}, {Person: "bob", Role: "member"}}, as("alice")); err == nil {
		t.Fatal("bob is let into the draft of alice's agent")
	}
	st := &registry.Store{Pool: pool}
	if err := st.Transfer(ctx, "ticket-triage", people["bob"], audit.Actor{Name: "ops", Token: "ops"}); err != nil {
		t.Fatal(err)
	}
	o, err := eng.GetObject(ctx, id)
	if err != nil || len(o.Members) != 1 || o.Members[0].Person != "bob" {
		t.Fatalf("after the agent was handed over: %+v %v", o.Members, err)
	}
	// an archived draft is no draft: the next one starts with none of its changes
	archived := true
	if _, err := eng.UpdateObjectAs(ctx, id, run.ObjectUpdate{Archived: &archived}, as("bob")); err != nil {
		t.Fatal(err)
	}
	next, created, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("bob"))
	if err != nil || !created || next == id {
		t.Fatalf("a draft after the archive: %s %v %v", next, created, err)
	}
	if d, err = eng.GetAgentDraft(ctx, next); err != nil || len(d.Files) != 0 || d.Base != "1.2.0" {
		t.Fatalf("%+v %v", d, err)
	}
}

// The object an agent was published from becomes its draft again, with what was said about the agent;
// files changed after the publication stay changes.
func TestDraftAdopts(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "triage", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	for i, f := range exampleFiles(t, "ticket-triage", nil) {
		items = append(items, map[string]any{"id": fmt.Sprintf("f%d", i), "path": f.Path, "content": f.Content})
	}
	set := func(items []map[string]any) {
		t.Helper()
		b, _ := json.Marshal(items)
		o, _ := eng.GetObject(ctx, obj.ID)
		if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: b, Rev: o.Rev}, "work": {Value: json.RawMessage(`"Sorts tickets"`), Rev: o.Rev}}, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	set(items)
	w, id, code := ask(t, eng, obj.ID)
	if code != "" {
		t.Fatal(code)
	}
	if status, why := confirm(t, pool, eng, w, id); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	// a new agent is linked by its publication
	if d, err := eng.GetAgentDraft(ctx, obj.ID); err != nil || d.Agent != "ticket-triage" || d.Base != "1.0.0" || len(d.Files) != 0 {
		t.Fatalf("after the first publication: %+v %v", d, err)
	}
	// as before 025: no link, the whole package in the state, one file changed and one gone since
	items = slices.DeleteFunc(items, func(m map[string]any) bool { return strings.HasSuffix(m["path"].(string), "refund.yml") })
	for _, m := range items {
		if m["path"] == "persona.md" {
			m["content"] = "Calm.\n"
		}
	}
	b, _ := json.Marshal(map[string]any{"work": "Sorts tickets", "package": items})
	if _, err := pool.Exec(ctx, `DELETE FROM agent_drafts`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE objects SET state = $2 WHERE id = $1`, obj.ID, b); err != nil {
		t.Fatal(err)
	}
	got, created, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil || !created || got != obj.ID {
		t.Fatalf("%s %v %v", got, created, err)
	}
	d, err := eng.GetAgentDraft(ctx, got)
	if err != nil || fmt.Sprint(d.Files) != "[{persona.md M} {scenarios/classify/eval/cases/refund.yml D}]" {
		t.Fatalf("%+v %v", d, err)
	}
	if o, _ := eng.GetObject(ctx, got); o.State["work"] != "Sorts tickets" {
		t.Fatalf("the brief: %v", o.State["work"])
	}
}

// Why an agent has no draft is said when it is asked for.
func TestDraftRefusals(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "0a1b2c3d4e5f", triage(t, "1.0.0", nil))
	eng := startPublisher(t, pool)
	ctx := tenant.Background()
	open := func(agent, builder string) string {
		_, _, err := eng.OpenAgentDraft(ctx, agent, builder, "platform", as("alice"))
		return publishCode(err)
	}
	if c := open("ticket-triage", "alert-triage"); c != "source_git" {
		t.Errorf("published from Git: %q", c)
	}
	if c := open("alert-triage", "alert-triage"); c != "self_target" {
		t.Errorf("itself: %q", c)
	}
	if _, err := pool.Exec(ctx, `UPDATE agent_versions SET git_sha = 'api', has_files = false WHERE agent = 'ticket-triage'`); err != nil {
		t.Fatal(err)
	}
	if c := open("ticket-triage", "alert-triage"); c != "no_files" {
		t.Errorf("files not kept: %q", c)
	}
	if _, err := pool.Exec(ctx, `UPDATE agent_versions SET has_files = true WHERE agent = 'ticket-triage'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET owner_id = $1 WHERE name = 'alert-triage'`, people["bob"]); err != nil {
		t.Fatal(err)
	}
	if c := open("ticket-triage", "alert-triage"); c != "builder_off" {
		t.Errorf("a builder of a person: %q", c)
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET owner_id = (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform') WHERE name = 'alert-triage'`); err != nil {
		t.Fatal(err)
	}
	applyPackage(t, pool, "1.0.1", run.Package{Scenarios: writerPackage().Scenarios, Connections: writerPackage().Connections, Object: func() *run.ObjectSpec {
		o := *writerPackage().Object
		o.Schema = strings.Replace(o.Schema, `"x-charter-files":"changes",`, "", 1)
		return &o
	}()})
	if c := open("ticket-triage", "alert-triage"); c != "builder_off" {
		t.Errorf("a builder that marks no files: %q", c)
	}
}
