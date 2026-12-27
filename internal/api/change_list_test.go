package api_test

import (
	"encoding/json"
	"strings"
	"testing"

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
func TestQuestionAboutSteps(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	var p run.Package
	var raw []byte
	ctx := tenant.Background()
	if err := e.pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE agent = 'sorter'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	scn := p.Scenarios["sort"]
	const fn = "tracker.assign_issue"
	scn.SetActions([]run.ActionStep{{ID: "first", Title: "Assign the task", Function: fn}, {ID: "second", Title: "Assign it again", Function: fn},
		{ID: "third", Title: "And once more", Function: fn, Needs: []string{"second"}}}, nil)
	p.Scenarios["sort"] = scn
	raw, _ = json.Marshal(p)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "1.1.0", "sha2", raw); err != nil {
		t.Fatal(err)
	}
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
	ctx := tenant.Background()
	var raw []byte
	var p run.Package
	if err := e.pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE agent = 'sorter'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &p)
	scn := p.Scenarios["sort"]
	scn.SetActions([]run.ActionStep{{ID: "first", Function: "tracker.assign_issue"}, {ID: "second", Function: "tracker.assign_issue"}}, nil)
	p.Scenarios["sort"] = scn
	raw, _ = json.Marshal(p)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "1.1.0", "sha2", raw); err != nil {
		t.Fatal(err)
	}
	id := e.event(t, "OPS-1", origin)
	if st, text := e.done(t, id); st != "ok" || e.sent() != 2 {
		t.Fatalf("%s %s, %d requests", st, text, e.sent())
	}
	if n := e.one(t, `SELECT count(*)::text FROM tool_changes WHERE run_id = $1 AND outcome = 'done' AND mode = 'auto'`, id); n != "2" {
		t.Errorf("%s changes kept", n)
	}
	e.s.Journal = journal.New(e.pool, journal.Options{})
	code, doc := rawCall(t, e.env, "GET", "/v1/journal/runs/"+id, "alice", nil)
	if code != 200 || !strings.Contains(doc, `"changes":[{"id":"first","title":"first","function":"tracker.assign_issue","important":false,"state":"done"}`) {
		t.Errorf("the run in the journal: %d %s", code, doc)
	}
}
