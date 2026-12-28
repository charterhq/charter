package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

type stepsDoc struct {
	Fingerprint string
	Code        string
	Steps       []struct {
		ID, Title, State, Reason, Detail string
		Args                             map[string]string
		Change                           *struct {
			Target string
			ActsAs string `json:"acts_as"`
		}
	}
}

func (d stepsDoc) states() string {
	var out []string
	for _, s := range d.Steps {
		w := s.ID + "=" + s.State
		if s.Reason != "" {
			w += "/" + s.Reason
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// A question about several changes with the key of the owner: only they read it, look at what a tick changes and answer
// it. One of the steps asks for nothing itself and is asked about all the same: it comes after one that does.
// does gives the agent a version that makes these changes.
func (e *changeEnv) does(t *testing.T, steps []run.ActionStep, reads ...string) {
	t.Helper()
	ctx := tenant.Background()
	var raw []byte
	var p run.Package
	if err := e.pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE agent = 'sorter'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	scn := p.Scenarios["sort"]
	scn.SetActions(steps, nil)
	scn.Tools = append(scn.Tools, reads...)
	p.Scenarios["sort"] = scn
	raw, _ = json.Marshal(p)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "1.1.0", "sha2", raw); err != nil {
		t.Fatal(err)
	}
}

// The owner of the keys is written to once, whatever number of changes wait, and reads names where the values are
// numbers. A name comes only of what the agent itself may read: without it the value is there alone.
func TestOneQuestionWithNames(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	ctx := tenant.Background()
	file := strings.Replace(e.file, `target: issue_key, expect: "$.key"}`,
		`target: issue_key, expect: "$.key", show: {issue_key: {function: list_projects, items: "$[*]", match: "$.key", title: "$.name"}}}`, 1)
	if file == e.file {
		t.Fatal("the file has no such function")
	}
	if _, err := integration.Apply(ctx, e.pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	e.does(t, []run.ActionStep{{ID: "first", Title: "Assign the task", Function: "tracker.assign_issue"}, {ID: "second", Function: "tracker.assign_issue"}}, "tracker.list_projects")
	if _, err := e.pool.Exec(ctx, `INSERT INTO connection_places (agent, system, channel, confirmed_by, confirmed_at) VALUES ('sorter', 'chat', 'dm-alice', $1, now())`, e.alice); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"", "The printer"} {
		e.connect(t, "approval")
		if name != "" {
			code, v, raw := e.do(t, "GET", at, "alice", nil)
			if code != 200 {
				t.Fatal(raw)
			}
			if code, _, raw = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{},
				"list_projects": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}}}); code != 200 {
				t.Fatalf("agree: %d %s", code, raw)
			}
		}
		id := e.event(t, "OPS-1", origin)
		w, _ := e.wait(t, id)
		soon(t, "the buttons", func() bool { return len(e.ch.ApprovalRequests()) > i })
		soon(t, "the step to end", func() bool {
			return e.one(t, `SELECT count(*)::text FROM river_job WHERE kind = 'charter_run_step' AND state = 'running'`) == "0"
		})
		asked := e.ch.ApprovalRequests()
		if r := asked[len(asked)-1]; len(asked) != i+1 || r.WaitID != w || len(r.Steps) != 2 || r.Steps[0].Shown["issue_key"] != name || r.Steps[1].Shown["issue_key"] != name {
			t.Errorf("asked %d times, the last: %+v", len(asked), r)
		}
		if _, doc := rawCall(t, e.env, "GET", "/v1/waits/"+w, "alice", nil); strings.Contains(doc, `"shown":{"issue_key":"The printer"}`) != (name != "") {
			t.Errorf("the question in the interface: %s", doc)
		}
		if n := e.one(t, `SELECT count(*)::text FROM journal_events WHERE run_id = $1 AND kind LIKE 'tool.%'`, id); n != "0" {
			t.Errorf("%s events of a name nobody asked for", n)
		}
		if err := e.s.Engine.ResolveSteps(ctx, w, driver.Person{ID: "alice", Login: "alice"}, asked[len(asked)-1].Fingerprint, []string{"first"}); err != nil {
			t.Fatal(err)
		}
		if st, text := e.done(t, id); st != "ok" || e.sent() != i+1 {
			t.Fatalf("%s %s, %d requests", st, text, e.sent())
		}
		code, doc := rawCall(t, e.env, "GET", "/v1/runs/"+id, "alice", nil)
		var d struct {
			Done    int `json:"changes_done"`
			Total   int `json:"changes_total"`
			Actions []struct {
				ID, Title, Function, State, Reason string
				Args                               map[string]string
			}
		}
		if err := json.Unmarshal([]byte(doc), &d); err != nil || code != 200 || d.Done != 1 || d.Total != 1 || len(d.Actions) != 2 || d.Actions[0].Title != "Assign the task" ||
			d.Actions[0].State != "done" || d.Actions[0].Args["issue_key"] != "OPS-1" || d.Actions[1].State != "declined" || d.Actions[1].Reason != "person" {
			t.Errorf("the run: %d %s", code, doc)
		}
	}
}

// In a talk the words of the core about the steps are data the interface says in the language of the person; the history
// the agent reads later keeps the words.
func TestStepsInATalk(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	ctx := tenant.Background()
	e.does(t, []run.ActionStep{{ID: "first", Title: "Assign the task", Function: "tracker.assign_issue"}, {ID: "second", Title: "Assign it again", Function: "tracker.assign_issue"}})
	if _, err := e.pool.Exec(ctx, `UPDATE agent_versions SET package = jsonb_set(jsonb_set(package, '{connections,main,triggers,chat}', '{"receiver":"web"}'),
		'{scenarios,sort,triggers}', '[{"type":"event","source":"tickets"},{"type":"message","source":"chat"}]') WHERE agent = 'sorter'`); err != nil {
		t.Fatal(err)
	}
	_, id := startTalk(t, e.env, "sorter", "alice", uuid.NewString(), "sort it")
	w, _ := e.wait(t, id)
	_, raw := rawCall(t, e.env, "GET", "/v1/waits/"+w, "alice", nil)
	var d stepsDoc
	_ = json.Unmarshal([]byte(raw), &d)
	if code, raw := rawCall(t, e.env, "POST", "/v1/waits/"+w+"/resolve", "alice", map[string]any{"decision": "approve", "fingerprint": d.Fingerprint, "steps": []string{"first"}}); code != 200 {
		t.Fatal(raw)
	}
	e.done(t, id)
	var text, parts string
	if err := e.pool.QueryRow(ctx, `SELECT text, parts::text FROM conversation_messages WHERE run_id = $1 AND role = 'agent' ORDER BY seq DESC LIMIT 1`, id).Scan(&text, &parts); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(text, "done 1 of 1.\n- Assign it again: left out by a person") {
		t.Errorf("the history: %s", text)
	}
	var got []run.Part
	if err := json.Unmarshal([]byte(parts), &got); err != nil {
		t.Fatal(err)
	}
	last := got[len(got)-1]
	if last.Name != "changes" || !strings.Contains(string(last.Data), `"second"`) || !strings.Contains(string(last.Data), `"declined"`) {
		t.Errorf("the parts: %s", parts)
	}
	for _, p := range got {
		if p.Type == "text" && strings.Contains(p.Text, "left out") {
			t.Errorf("said twice: %s", parts)
		}
	}
}

func TestQuestionAboutSteps(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	const fn = "tracker.assign_issue"
	e.does(t, []run.ActionStep{{ID: "first", Title: "Assign the task", Function: fn}, {ID: "second", Title: "Assign it again", Function: fn},
		{ID: "third", Title: "And once more", Function: fn, Needs: []string{"second"}}})
	call := func(who, method, path string, body any) (int, stepsDoc) {
		t.Helper()
		code, raw := rawCall(t, e.env, method, "/v1/"+path, who, body)
		var d stepsDoc
		_ = json.Unmarshal([]byte(raw), &d)
		return code, d
	}

	id := e.event(t, "OPS-1", origin)
	w, _ := e.wait(t, id)
	code, d := call("alice", "GET", "waits/"+w, nil)
	if code != 200 || d.states() != "first=waiting second=waiting third=waiting" || d.Steps[0].Title != "Assign the task" || d.Steps[0].Args["issue_key"] != "OPS-1" ||
		d.Steps[0].Change == nil || d.Steps[0].Change.Target != "OPS-1" || d.Steps[0].Change.ActsAs != "anna" {
		t.Fatalf("the question: %d %+v", code, d)
	}
	if code, seen := call("alice", "POST", "waits/"+w+"/preview", map[string]any{"steps": []string{"first", "third"}}); code != 200 ||
		seen.states() != "first=waiting second=declined/person third=declined/needs" || seen.Steps[2].Detail != "second" {
		t.Errorf("preview: %d %+v", code, seen)
	}
	for _, who := range []string{"bob", "cli-token"} {
		if code, _ := call(who, "POST", "waits/"+w+"/resolve", map[string]any{"decision": "approve", "fingerprint": d.Fingerprint}); code < 400 {
			t.Errorf("%s says yes with the key of alice: %d", who, code)
		}
	}
	if code, _ := call("bob", "POST", "waits/"+w+"/preview", map[string]any{"steps": []string{}}); code != 404 {
		t.Errorf("bob looks at it: %d", code)
	}
	if code, d := call("alice", "POST", "waits/"+w+"/resolve", map[string]any{"decision": "approve", "fingerprint": d.Fingerprint, "steps": []string{"first", "third"}}); code != 422 || d.Code != "steps_changed" {
		t.Errorf("steps nobody was shown: %d %+v", code, d)
	}
	if e.sent() != 0 {
		t.Fatal("a change went before the word of the owner")
	}
	if code, _ := call("alice", "POST", "waits/"+w+"/resolve", map[string]any{"decision": "approve", "fingerprint": d.Fingerprint, "steps": []string{"first"}}); code != 200 {
		t.Fatalf("alice: %d", code)
	}
	if st, text := e.done(t, id); st != "ok" || e.sent() != 1 {
		t.Fatalf("%s %s, %d requests", st, text, e.sent())
	}
	if code, _ := call("alice", "POST", "waits/"+w+"/preview", map[string]any{"steps": []string{}}); code != 409 {
		t.Errorf("an answered question: %d", code)
	}

	// the key is taken back while the question is open: nothing is left to ask about, and nothing went
	id = e.event(t, "OPS-1", origin)
	w, _ = e.wait(t, id)
	if code, _, _ := e.do(t, "DELETE", at, "alice", nil); code >= 300 {
		t.Fatal(code)
	}
	if st, text := e.done(t, id); st != "failed" || !strings.Contains(text, "took the connection to tracker back") || e.sent() != 1 {
		t.Errorf("%s %s, %d requests", st, text, e.sent())
	}
	if s := e.one(t, `SELECT state FROM waits WHERE id = $1`, w); s != "cancelled" {
		t.Errorf("the question is %s", s)
	}
}

// With "on its own" agreed to, the steps go by themselves, each with its own mark.
func TestStepsOnTheirOwn(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "auto")
	e.does(t, []run.ActionStep{{ID: "first", Function: "tracker.assign_issue"}, {ID: "second", Function: "tracker.assign_issue"}})
	id := e.event(t, "OPS-1", origin)
	if st, text := e.done(t, id); st != "ok" || e.sent() != 2 {
		t.Fatalf("%s %s, %d requests", st, text, e.sent())
	}
	if n := e.one(t, `SELECT count(*)::text FROM tool_changes WHERE run_id = $1 AND outcome = 'done' AND mode = 'auto'`, id); n != "2" {
		t.Errorf("%s changes kept", n)
	}
	e.s.Journal = journal.New(e.pool, journal.Options{})
	code, doc := rawCall(t, e.env, "GET", "/v1/journal/runs/"+id, "alice", nil)
	if code != 200 || !strings.Contains(doc, `"changes":[{"id":"first","title":"first","function":"tracker.assign_issue","important":false,"state":"done","by":"list"}`) {
		t.Errorf("the run in the journal: %d %s", code, doc)
	}
}
