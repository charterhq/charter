package api_test

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// connectEnv is an installation with the system tracker, a builder and the agent ticket-triage of alice, which was
// published without any system. No model works in it.
func connectEnv(t *testing.T, fix func(path, content string) string) (systemEnv, string) {
	t.Helper()
	return connectEnvWith(t, fix, nil)
}

func connectEnvWith(t *testing.T, fix func(path, content string) string, model *stub.Model) (systemEnv, string) {
	t.Helper()
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	starts := model != nil
	if !starts {
		model = &stub.Model{}
	}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(e.pool, drv, run.Config{ScheduleInterval: -1, Packages: &publish.Publisher{Pool: e.pool}})
	if err != nil {
		t.Fatal(err)
	}
	eng.SetSystems(e.systems)
	if starts {
		if err := eng.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	}
	e.s.Engine = eng
	params := `{"files": {{with index .state "package"}}{{json .}}{{else}}[]{{end}}}`
	builder := run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object", Tools: []string{run.BuiltinConnect},
			OutputSchema: json.RawMessage(`{"type":"object"}`), Triggers: []run.Trigger{{Type: "message", Source: "requests"}}},
			run.TransitionPrefix + "published": {Name: run.TransitionPrefix + "published", Level: 2, Autonomy: "act", Action: run.ActionPublish, Memory: "object",
				Approval:   &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel", Approvers: []string{"owner"}},
				Transition: &run.Transition{From: "request", To: "published", ResultArtifacts: ".artifacts", Params: params}}},
		Object: &run.ObjectSpec{Schema: strings.Replace(linkSchema, `"x-charter-files":"changes"`, `"x-charter-check":"package","x-charter-files":"changes"`, 1),
			Stages: []run.Stage{{ID: "request", Title: "Request"}, {ID: "published", Title: "Published"}},
			Transitions: []run.TransitionView{{From: "request", To: "published", Approvers: []string{"owner"}, Action: run.ActionPublish, Params: params},
				{From: "published", To: "request", On: "message", Label: "Fix"}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb}}}},
	}
	b, _ := json.Marshal(builder)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "builder", Team: "platform"}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	testdb.OpenAgent(t, e.pool, "builder")
	e.publishTriage(t, "1.0.0", fix)
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "builder", "platform", audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson})
	if err != nil {
		t.Fatal(err)
	}
	return e, id
}

// publishTriage applies a version of the example ticket-triage as an agent of alice.
func (e systemEnv) publishTriage(t *testing.T, version string, fix func(path, content string) string) {
	t.Helper()
	ctx := tenant.Background()
	dir := fstest.MapFS{}
	src := os.DirFS("../../examples/ticket-triage")
	if err := fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		c, err := fs.ReadFile(src, p)
		text := string(c)
		if fix != nil {
			text = fix(p, text)
		}
		dir[p] = &fstest.MapFile{Data: []byte(text)}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	l, problems, err := publish.FromFS(ctx, dir, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatalf("%v %v", problems, err)
	}
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: "ticket-triage", Team: "support", OwnerID: e.alice}, version, "", l.Source, l.Stored, registry.Origin{Files: l.Files, PublishedBy: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e systemEnv) draftOf(t *testing.T, id string) run.AgentDraft {
	t.Helper()
	d, err := e.s.Engine.GetAgentDraft(tenant.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The owner names a system the package knows nothing of: one card, one key, one word, and the draft has it, right
// for the check of the package. No model works on the way.
func TestConnectToDraft(t *testing.T) {
	e, id := connectEnv(t, nil)
	const wish = "&functions=get_issue,assign_issue"
	card := "ticket-triage/systems/tracker"
	at, consent := card+"?object="+id+wish, card+"/consent?object="+id+wish
	code, v, raw := e.do(t, "GET", at, "alice", nil)
	if code != 200 || v.State != "no_access" || v.of("assign_issue") != "needs_consent:" || !strings.Contains(raw, `"placement":{"scenario":"classify"`) {
		t.Fatalf("the card: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "GET", at, "bob", nil); code != http.StatusNotFound {
		t.Errorf("bob sees it: %d %s", code, raw)
	}
	if code, v, _ := e.do(t, "PUT", at, "alice", key("wrong-key-MARK-012345678")); code != 422 || v.Code != "not_accepted" {
		t.Errorf("a wrong key: %d %+v", code, v)
	}
	if code, v, raw = e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 || v.ActsAs != "anna" || v.Digest == "" {
		t.Fatalf("the key: %d %s", code, raw)
	}
	if d := e.draftOf(t, id); len(d.Files) != 0 {
		t.Fatalf("the draft changed before the word of the owner: %+v", d.Files)
	}
	say := func(who, digest, mode string) (int, systemView, string) {
		return e.do(t, "POST", consent, who, map[string]any{"digest": digest, "functions": map[string]any{"get_issue": map[string]any{},
			"assign_issue": map[string]any{"mode": mode, "when": "When the category is certain"}}})
	}
	if code, x, _ := e.do(t, "POST", consent, "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"when": " "}}}); code != 422 || x.Code != "when_required" {
		t.Errorf("no word when: %d %+v", code, x)
	}
	// by itself needs an event that names the issue: none is connected
	if code, v, _ := say("alice", v.Digest, "auto"); code != 422 || v.Code != "no_target" {
		t.Errorf("by itself with no event: %d %+v", code, v)
	}
	if code, x, _ := say("alice", "sha256:old", "approval"); code != 409 || x.Code != "stale" {
		t.Errorf("what they did not see: %d %+v", code, x)
	}
	if d := e.draftOf(t, id); len(d.Files) != 0 {
		t.Fatalf("a refusal changed the draft: %+v", d.Files)
	}
	if code, v, raw = say("alice", v.Digest, "approval"); code != 200 || v.of("get_issue") != "ok:" || v.of("assign_issue") != "ok:approval" {
		t.Fatalf("the word: %d %s", code, raw)
	}
	d := e.draftOf(t, id)
	if len(d.Files) != 3 || len(d.Problems) != 0 {
		t.Fatalf("the draft: %+v", d)
	}
	out, err := e.s.Engine.GetDraftFile(tenant.Background(), id, "scenarios/classify/output.schema.json")
	if err != nil || !strings.Contains(*out.Draft, `"description":"When the category is certain"`) || !strings.Contains(*out.Draft, `"issue_key"`) {
		t.Fatalf("the arguments: %v %+v", err, out)
	}
	// a second change goes after the first and takes nothing from it
	more := card + "?object=" + id + "&functions=post_message"
	if code, v, raw = e.do(t, "GET", more, "alice", nil); code != 200 {
		t.Fatalf("one more change: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "POST", card+"/consent?object="+id+"&functions=post_message", "alice", map[string]any{"digest": v.Digest,
		"functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}, "post_message": map[string]any{"mode": "approval", "when": "Always"}}}); code != 200 {
		t.Fatalf("the word for one more: %d %s", code, raw)
	}
	scn, err := e.s.Engine.GetDraftFile(tenant.Background(), id, "scenarios/classify/scenario.yml")
	if err != nil || !strings.Contains(*scn.Draft, `{id: assign_issue, title: "Assign an issue", function: tracker.assign_issue, input: assign_issue, confirm: person}`) ||
		strings.Index(*scn.Draft, "id: post_message") < strings.Index(*scn.Draft, "id: assign_issue") || len(e.draftOf(t, id).Problems) != 0 {
		t.Fatalf("two changes: %v %s %v", err, *scn.Draft, e.draftOf(t, id).Problems)
	}
	// the package names the system now: the same card without a wish, and the agent that works has none of it
	if code, v, raw := e.do(t, "GET", card+"?object="+id, "alice", nil); code != 200 || v.of("assign_issue") != "ok:approval" {
		t.Errorf("after it: %d %s", code, raw)
	}
	c := e.live.Snapshot().SystemConnectionOf(access.DefaultAgent("ticket-triage"), "", "tracker")
	if c == nil || len(c.Functions) != 0 {
		t.Errorf("the working version got it: %+v", c)
	}
	if n := e.one(t, `SELECT count(*)::text FROM runs`); n != "0" {
		t.Errorf("%s runs on the way", n)
	}

	// a step that gives other arguments than the function takes holds the publication, and says which
	holds := func() []string {
		t.Helper()
		o, err := e.s.Engine.GetObject(tenant.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return o.Transitions[0].Problems
	}
	if ps := holds(); len(ps) != 0 {
		t.Fatalf("the right arguments hold it: %q", ps)
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := e.pool.Exec(tenant.Background(), `UPDATE objects SET state = replace(state::text, $2, $3)::jsonb WHERE id = $1`, id, from, to); err != nil {
			t.Fatal(err)
		}
	}
	rename("issue_key", "issue_id")
	if ps := holds(); len(ps) != 1 || !strings.Contains(ps[0], `classify, step "Assign an issue": tracker.assign_issue: it `) || !strings.Contains(ps[0], "it has no argument issue_id") {
		t.Fatalf("other arguments: %q", ps)
	}
	rename("issue_id", "issue_key")
	if ps := holds(); len(ps) != 0 {
		t.Fatalf("mended: %q", ps)
	}
}

// The agent goes live in its settings while its draft has a system: the move to the new version keeps both. A
// declaration lost by hand is written again by the card, though the draft does not load without it.
func TestConnectSurvivesNewVersion(t *testing.T) {
	const agentFile, scenarioFile = "agent.yml", "scenarios/classify/scenario.yml"
	e, id := connectEnv(t, nil)
	ctx := tenant.Background()
	alice := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	at := "ticket-triage/systems/tracker"
	connect := func(functions string, choices map[string]any) {
		t.Helper()
		q := "?object=" + id + "&functions=" + functions
		code, v, raw := e.do(t, "GET", at+q, "alice", nil)
		if code == 200 && v.Digest == "" {
			code, v, raw = e.do(t, "PUT", at+q, "alice", key(annaKey))
		}
		if code != 200 {
			t.Fatalf("the card: %d %s", code, raw)
		}
		if code, _, raw := e.do(t, "POST", at+"/consent"+q, "alice", map[string]any{"digest": v.Digest, "functions": choices}); code != 200 {
			t.Fatalf("the word: %d %s", code, raw)
		}
	}
	has := func(path, text string) bool {
		t.Helper()
		f, err := e.s.Engine.GetDraftFile(ctx, id, path)
		if err != nil || f.Draft == nil {
			t.Fatalf("%s: %+v %v", path, f, err)
		}
		return strings.Contains(*f.Draft, text)
	}
	both := map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval", "when": "When the category is certain"}}
	connect("get_issue,assign_issue", both)

	e.publishTriage(t, "1.0.1", func(p, c string) string {
		if p == agentFile {
			return strings.Replace(strings.Replace(c, "version: 1.0.0", "version: 1.0.1", 1), "status: shadow", "status: active", 1)
		}
		return c
	})
	d, err := e.s.Engine.RebaseDraft(ctx, id, alice)
	if err != nil || d.Stale || len(d.Conflicts) != 0 || len(d.Problems) != 0 || len(d.Files) != 3 {
		t.Fatalf("moved: %+v %v", d, err)
	}
	if !has(agentFile, "status: active") || !has(agentFile, "assign_issue") {
		t.Fatal("agent.yml lost a side")
	}

	if d, err = e.s.Engine.ResetDraft(ctx, id, agentFile, alice); err != nil || len(d.Problems) == 0 {
		t.Fatalf("the draft without the declaration loads: %+v %v", d, err)
	}
	connect("get_issue,assign_issue", both)
	if d = e.draftOf(t, id); len(d.Problems) != 0 || !has(agentFile, "get_issue") || !has(scenarioFile, "tracker.assign_issue") {
		t.Fatalf("mended: %+v", d)
	}
}

// What cannot be is said, and nothing is written.
func TestConnectRefusals(t *testing.T) {
	e, id := connectEnv(t, nil)
	for q, want := range map[string]string{
		"tracker?functions=fly":                      "function_unknown",
		"wiki?functions=read":                        "system_unknown",
		"tracker?functions=get_issue&scenario=other": "scenario_required",
	} {
		if code, v, raw := e.do(t, "GET", "ticket-triage/systems/"+q+"&object="+id, "alice", nil); code < 400 || v.Code != want {
			t.Errorf("%s: %d %s", q, code, raw)
		}
	}
	broken, brokenID := connectEnv(t, func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "tools: []", "tools: &none []", 1)
		}
		return c
	})
	if code, v, raw := broken.do(t, "GET", "ticket-triage/systems/tracker?functions=get_issue&object="+brokenID, "alice", nil); code != 422 || v.Code != "write_unsupported" {
		t.Errorf("an anchor: %d %s", code, raw)
	}
	if code, _, _ := e.do(t, "GET", "ticket-triage/systems/tracker?functions=get_issue&object="+uuid.NewString(), "alice", nil); code != 404 {
		t.Errorf("no such draft: %d", code)
	}
}

// A model asks for a system the draft does not name, for its owner only; the call gives nothing by itself.
func TestConnectAskedByModel(t *testing.T) {
	args := `{"kind":"system","name":"tracker","functions":[{"name":"get_issue"},{"name":"assign_issue","mode":"auto","when":"Always"}]}`
	model := &stub.Model{Outputs: []string{`{}`, `{}`}, ToolCalls: [][]stub.ToolCall{{{Tool: run.ConnectTool, Args: args}}, {{Tool: run.ConnectTool, Args: args}}}}
	e, id := connectEnvWith(t, nil, model)
	ctx := tenant.Background()
	// the owner has a key: the model may name it, and hears nothing else of it
	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys", "alice", map[string]any{"system": "tracker", "name": "Service", "fields": map[string]string{"key": annaKey}}); code != 200 {
		t.Fatalf("a key: %d %s", code, raw)
	}
	for _, who := range []struct {
		name    string
		account uuid.UUID
		want    string
	}{{"alice", e.alice, `"state":"no_access"`}, {"bob", e.bob, "only the owner"}} {
		conv, _, err := e.s.Engine.OpenConversation(ctx, id, "", "alice")
		if err != nil {
			t.Fatal(err)
		}
		said, _, _, err := e.s.Engine.Say(ctx, id, conv.ID, uuid.NewString(), who.name, nil, "connect the tracker", run.Attachments{Account: who.account})
		if err != nil {
			t.Fatal(err)
		}
		soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, said) == "done" })
		if n := len(model.ToolResults); n == 0 || !strings.Contains(model.ToolResults[n-1][0], who.want) {
			t.Errorf("%s: %v", who.name, model.ToolResults)
		}
		if told := strings.Contains(model.ToolResults[len(model.ToolResults)-1][0], `"keys":[{"name":"Service","acts_as":"anna","state":"ok"}]`); told != (who.name == "alice") {
			t.Errorf("%s is told of the keys: %v, %v", who.name, told, model.ToolResults)
		}
	}
	if d := e.draftOf(t, id); len(d.Files) != 0 || e.one(t, `SELECT count(*)::text FROM system_connections`) != "0" {
		t.Errorf("asking changed something: %+v", d.Files)
	}
}

// The draft of a published agent does not load: the model learns the state of the connections of the version that works
// and what is wrong with the draft, and its input names what waits for the owner.
func TestConnectBrokenDraft(t *testing.T) {
	ask := func(args string) []stub.ToolCall { return []stub.ToolCall{{Tool: run.ConnectTool, Args: args}} }
	model := &stub.Model{Outputs: []string{`{}`, `{}`, `{}`, `{}`}, ToolCalls: [][]stub.ToolCall{
		ask(`{"kind":"system","name":"tracker","functions":[{"name":"get_issue"}]}`),
		ask(`{"kind":"system","name":"tracker"}`),
		ask(`{}`),
		ask(`{"kind":"system","name":"docs","functions":[{"name":"fly"}]}`),
	}}
	e, id := connectEnvWith(t, func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "tools: []", "tools: [{ref: tracker, functions: [get_issue]}]", 1)
		}
		if p == "scenarios/classify/scenario.yml" {
			return strings.Replace(strings.Replace(c, "level: 1", "level: 2", 1), "  autonomy: advise", "  tools: [tracker.get_issue]\n  autonomy: advise", 1)
		}
		return c
	}, model)
	ctx := tenant.Background()
	const at = "ticket-triage/systems/tracker"
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("the key: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}}}); code != 200 {
		t.Fatalf("the word: %d %s", code, raw)
	}
	for _, q := range []string{
		`UPDATE system_keys SET state = 'refused', check_reason = 'not_accepted'`,
		`UPDATE system_connections SET state = 'refused', check_reason = 'not_accepted'`,
		`UPDATE objects SET state = '{"package": [{"id": "persona.md", "path": "persona.md", "deleted": true}]}' WHERE id = '` + id + `'`,
	} {
		if _, err := e.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if d := e.draftOf(t, id); len(d.Problems) == 0 {
		t.Fatalf("the draft loads: %+v", d)
	}
	conv, _, err := e.s.Engine.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{
		{`"state":"refused"`, `"agent":"ticket-triage"`, `"draft":"The draft does not load`, `persona`, `"keys":[`},
		{`"state":"refused"`, `"draft":"The draft does not load`},
		{`"connections":[{`, `"state":"refused"`, `"draft":"The draft does not load`},
		{`no system \"docs\"`},
	} {
		said, _, _, err := e.s.Engine.Say(ctx, id, conv.ID, uuid.NewString(), "alice", nil, "is the key all right?", run.Attachments{Account: e.alice})
		if err != nil {
			t.Fatal(err)
		}
		soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, said) == "done" })
		if len(model.ToolResults) != i+1 {
			t.Fatalf("answers: %v", model.ToolResults)
		}
		got := model.ToolResults[i][0]
		for _, w := range want {
			if !strings.Contains(got, w) && !strings.Contains(got, strings.ReplaceAll(w, `\"`, `"`)) {
				t.Errorf("answer %d has no %s: %s", i, w, got)
			}
		}
		// a card of the published agent: its key is replaced though the draft does not load
		if strings.Contains(got, `"object"`) {
			t.Errorf("answer %d is of the draft: %s", i, got)
		}
	}
	if in := string(model.Inputs[0]); !strings.Contains(in, `"connections": [{"kind": "system", "name": "tracker", "state": "refused"}]`) {
		t.Errorf("the input: %s", in)
	}
}

// A model does not write a system of the catalog into the files: it is told of the card, and what it answers with
// is kept without the change. What waits for the owner stands in its input.
func TestModelWritesNoSystem(t *testing.T) {
	write := `{"state_ops":[{"op":"edit","field":"package","id":"agent.yml","old":"  tools: []","new":"  tools: [{ref: tracker, functions: [get_issue]}]"}]}`
	model := &stub.Model{Outputs: []string{write, write, write, `{}`}}
	e, id := connectEnvWith(t, nil, model)
	ctx := tenant.Background()
	conv, _, err := e.s.Engine.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	say := func() string {
		said, _, _, err := e.s.Engine.Say(ctx, id, conv.ID, uuid.NewString(), "alice", nil, "work in the tracker", run.Attachments{Account: e.alice})
		if err != nil {
			t.Fatal(err)
		}
		soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, said) == "done" })
		return e.one(t, `SELECT status || ': ' || error FROM runs WHERE id = $1`, said)
	}
	if got := say(); !strings.HasPrefix(got, "ok: ") || !strings.Contains(got, "Charter writes it itself") {
		t.Errorf("%s", got)
	}
	if d := e.draftOf(t, id); len(d.Files) != 0 {
		t.Errorf("written: %+v", d.Files)
	}
	// connected by the owner: the package names it, taken back it waits again
	const q = "&functions=get_issue"
	at := "ticket-triage/systems/tracker"
	_, v, _ := e.do(t, "PUT", at+"?object="+id+q, "alice", key(annaKey))
	if code, _, raw := e.do(t, "POST", at+"/consent?object="+id+q, "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}}}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _, raw := e.do(t, "DELETE", at+"?object="+id, "alice", nil); code != http.StatusNoContent {
		t.Fatalf("%d %s", code, raw)
	}
	say()
	in := string(model.Inputs[len(model.Inputs)-1])
	if !strings.Contains(in, `"connections": [{"kind": "system", "name": "tracker", "state": "revoked"}]`) {
		t.Errorf("the input: %s", in)
	}
}

// An action written before there was a list is no system the model brings in: a draft that kept a file of that form is put
// right by the model, without a card.
func TestModelRewritesOldAction(t *testing.T) {
	const act = "  autonomy: act\n  action: tracker.add_comment\n"
	edit := func(path, from, to string) string {
		b, _ := json.Marshal(map[string]any{"state_ops": []map[string]string{{"op": "edit", "field": "package", "id": path, "old": from, "new": to}}})
		return string(b)
	}
	model := &stub.Model{Outputs: []string{
		edit("scenarios/classify/scenario.yml", act, "  autonomy: act\n  actions: [{id: note, title: Comment, function: tracker.add_comment, confirm: none}]\n"),
		edit("agent.yml", "max_steps: 2", "max_steps: 3"),
	}}
	e, id := connectEnvWith(t, func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "tools: []", "tools: [{ref: tracker, functions: [add_comment]}]", 1)
		}
		return c
	}, model)
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE objects SET state = jsonb_build_object('package', jsonb_build_array(jsonb_build_object('id', f.path, 'path', f.path,
		'content', replace(convert_from(f.content, 'UTF8'), E'  autonomy: advise\n', $2)))) FROM agent_version_files f WHERE objects.id = $1 AND f.path = 'scenarios/classify/scenario.yml'`, id, act); err != nil {
		t.Fatal(err)
	}
	conv, _, err := e.s.Engine.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"put it right", "and one step more"} {
		said, _, _, err := e.s.Engine.Say(ctx, id, conv.ID, uuid.NewString(), "alice", nil, text, run.Attachments{Account: e.alice})
		if err != nil {
			t.Fatal(err)
		}
		soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, said) == "done" })
		if got := e.one(t, `SELECT status || ': ' || error FROM runs WHERE id = $1`, said); got != "ok: " {
			t.Errorf("%s: %s", text, got)
		}
	}
	if d := e.draftOf(t, id); len(d.Problems) != 0 || len(d.Files) != 2 {
		t.Errorf("%+v", d)
	}
}

// The confirmation of a publication names a system as the installation does: its title, what each function does, and
// whether a change asks each time.
func TestPublishNamesSystems(t *testing.T) {
	e, id := connectEnvWith(t, nil, &stub.Model{})
	const wish = "&functions=get_issue,assign_issue"
	card := "ticket-triage/systems/tracker"
	code, v, raw := e.do(t, "PUT", card+"?object="+id+wish, "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("the key: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "POST", card+"/consent?object="+id+wish, "alice", map[string]any{"digest": v.Digest,
		"functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval", "when": "when it is clear who takes it"}}}); code != 200 {
		t.Fatalf("the word: %d %s", code, raw)
	}
	ctx := tenant.Background()
	obj, err := e.s.Engine.GetObject(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Engine.StartTransition(ctx, id, "published", obj.Rev, audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}); err != nil {
		t.Fatal(err)
	}
	var s *run.PublishSummary
	soon(t, "the confirmation", func() bool {
		o, err := e.s.Engine.GetObject(ctx, id)
		if err == nil && len(o.Waits) == 1 {
			s = o.Waits[0].Summary
		}
		return s != nil
	})
	if len(s.Systems) != 1 || s.Systems[0].Name != "tracker" || s.Systems[0].Title != "Tracker" || len(s.Systems[0].Functions) != 2 {
		t.Fatalf("systems: %+v", s.Systems)
	}
	for _, f := range s.Systems[0].Functions {
		if f.Title == "" || f.Name == "get_issue" && f.Effect != "read" || f.Name == "assign_issue" && (f.Effect != "change" || f.Mode != "approval") {
			t.Errorf("function: %+v", f)
		}
	}
	if len(s.Places) != 1 || s.Places[0].Needed {
		t.Errorf("a published agent changes its place in the settings: %+v", s.Places)
	}
}

// "By itself" said in the draft that changes nothing is said of the agent: there is no publication for it to wait for.
// The list of the steps reads the same word as the card. Once the draft has a change, the word waits for it.
func TestAgreedInUnchangedDraft(t *testing.T) {
	e, id := connectEnv(t, func(p, c string) string {
		switch p {
		case "scenarios/classify/scenario.yml":
			return strings.Replace(c, "  autonomy: advise\n", "  autonomy: act\n  actions:\n    - {id: tell, title: Tell the team, function: tracker.post_message, input: tell, confirm: none}\n", 1)
		case "agent.yml":
			return strings.Replace(c, "  tools: []\n", "  tools: [{ref: tracker, functions: [post_message]}]\n", 1)
		case "scenarios/classify/output.schema.json":
			return strings.Replace(c, `"properties": {`, `"properties": {"tell": {"type": "object"},`, 1)
		}
		return c
	})
	const at = "ticket-triage/systems/tracker"
	say := func(of, mode string) {
		t.Helper()
		_, v, _ := e.do(t, "GET", at+of, "alice", nil)
		choice := map[string]any{"mode": mode}
		if mode == "auto" {
			choice["recipient"] = "ch-1"
		}
		if code, _, raw := e.do(t, "POST", at+"/consent"+of, "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"post_message": choice}}); code != 200 {
			t.Fatalf("the word %s of %q: %d %s", mode, of, code, raw)
		}
	}
	check := func(what, agent, draftSays, held string) {
		t.Helper()
		_, a, _ := e.do(t, "GET", at, "alice", nil)
		_, d, _ := e.do(t, "GET", at+"?object="+id, "alice", nil)
		steps, err := e.s.Engine.DraftSteps(tenant.Background(), id)
		if err != nil || len(steps.Scenarios) != 1 {
			t.Fatalf("%s: %+v %v", what, steps, err)
		}
		if got := steps.Scenarios[0].Steps[0].Held; a.of("post_message") != agent || d.of("post_message") != draftSays || got != held {
			t.Errorf("%s: the agent %s, the draft %s, held %q", what, a.of("post_message"), d.of("post_message"), got)
		}
	}
	if code, _, raw := e.do(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	say("", "approval")
	check("agreed with a question", "ok:approval", "ok:approval", run.HeldAgreement)
	of := "?object=" + id
	say(of, "auto")
	check("by itself, nothing changed", "ok:auto", "ok:auto", "")
	yes := true
	if _, err := e.s.Engine.SetDraftStep(tenant.Background(), id, "classify", "tell", draft.StepChoice{Important: &yes}, "alice"); err != nil {
		t.Fatal(err)
	}
	say(of, "approval")
	check("asks, in a draft with a change", "ok:auto", "ok:approval", run.HeldAgreement)
	say("", "approval")
	say(of, "auto")
	check("by itself, in a draft with a change", "ok:approval", "ok:auto", "")
}

// A new agent whose model is to change something while it works is not told to be ready without a word: allowed with a
// question, the change is never made. It holds nothing.
func TestMidwayAllowedWithAQuestion(t *testing.T) {
	e, id := connectEnv(t, func(p, c string) string {
		switch p {
		case "scenarios/classify/scenario.yml":
			return strings.Replace(c, "  autonomy: advise\n", "  autonomy: act\n  changes: [{function: tracker.assign_issue, max: 1}]\n", 1)
		case "agent.yml":
			return strings.Replace(c, "  tools: []\n", "  tools: [{ref: tracker, functions: [assign_issue]}]\n", 1)
		}
		return c
	})
	// the draft of an agent nobody published yet: its files are all its own
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE objects SET state = jsonb_build_object('package', (SELECT jsonb_agg(jsonb_build_object('id', f.path, 'path', f.path, 'content', convert_from(f.content, 'UTF8')))
		FROM agent_version_files f JOIN agent_versions v ON v.id = f.version_id WHERE v.agent = 'ticket-triage')) WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM agent_drafts WHERE object_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	held := func() (midway []run.DraftMidway, problems []string) {
		t.Helper()
		o, err := e.s.Engine.GetObject(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return o.Transitions[0].Midway, o.Transitions[0].Problems
	}
	if m, _ := held(); len(m) != 0 {
		t.Fatalf("nobody has said anything yet: %+v", m)
	}
	at := "builder/systems/tracker"
	code, v, raw := e.do(t, "PUT", at+"?object="+id, "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("enter: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "POST", at+"/consent?object="+id, "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"assign_issue": map[string]any{"mode": "approval"}}}); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
	m, ps := held()
	if len(m) != 1 || m[0].Function != "tracker.assign_issue" || m[0].Title != "Assign an issue" || m[0].Held != run.HeldAgreement || len(ps) != 0 {
		t.Errorf("allowed with a question: %+v, problems %q", m, ps)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE system_connections SET functions = jsonb_set(functions, '{assign_issue,mode}', '"auto"'), draft = NULL`); err != nil {
		t.Fatal(err)
	}
	if m, _ := held(); len(m) != 0 {
		t.Errorf("allowed by itself: %+v", m)
	}
}
