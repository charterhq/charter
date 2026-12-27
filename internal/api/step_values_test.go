package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// recorder keeps what went to the server.
type recorder struct {
	mu   sync.Mutex
	sent []string
	// lose is a function whose next call does not leave.
	lose string
}

type recorded struct {
	tools.Backend
	r *recorder
}

func (b recorded) Call(ctx context.Context, agent, fn string, args json.RawMessage) (json.RawMessage, error) {
	if fn == "create_issue" || fn == "assign_issue" || fn == "post_message" {
		b.r.mu.Lock()
		lost := b.r.lose == fn
		if b.r.lose = strings.TrimPrefix(b.r.lose, fn); !lost {
			b.r.sent = append(b.r.sent, fn+" "+string(args))
		}
		b.r.mu.Unlock()
		if lost {
			return nil, driver.ErrNotSent
		}
	}
	return b.Backend.Call(ctx, agent, fn, args)
}

func (r *recorder) take() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := strings.Join(r.sent, "\n")
	r.sent = nil
	return out
}

const (
	newIssue  = `create_issue: {title: "Create an issue", effect: change, expect: "$.issue", answer: {key: {path: "$.issue.key"}, url: {path: "$.issue.url"}}, creates: key}`
	tellThem  = "We have {{ .steps.create.answer.key }}: {{ .output.issue.summary }}"
	stepsSaid = `{"issue":{"summary":"No metrics"},"assign":{"issue_key":"made up"},"tell":{"channel_id":"c1"}}`
)

// valuesEnv is an agent that creates an issue, assigns it and writes its number to a channel; the server answers the
// creation with answer.
func valuesEnv(t *testing.T, edit func(steps []run.ActionStep)) (*changeEnv, *recorder) {
	t.Helper()
	rec := &recorder{}
	outputs := make([]string, 12)
	for i := range outputs {
		outputs[i] = stepsSaid
	}
	e := &changeEnv{systemEnv: newSystemEnvWith(t, "    isolated_keys: true\n", run.ConnActive, &stub.Model{Outputs: outputs}, func(b tools.Backend) tools.Backend { return recorded{b, rec} }), h: &between{}}
	e.srv.SetFunctions([]string{"list_projects", "get_issue", "whoami", "get_channel"}, []string{"assign_issue", "create_issue", "post_message"})
	e.srv.SetAnswer("post_message", `{"id":"m1"}`)
	ctx := tenant.Background()
	file := strings.Replace(e.file, "      get_channel:", "      "+newIssue+"\n      get_channel:", 1)
	if _, err := integration.Apply(ctx, e.pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	steps := []run.ActionStep{{ID: "create", Title: "Create the issue", Function: "tracker.create_issue", Input: "issue"},
		{ID: "assign", Title: "Assign it", Function: "tracker.assign_issue", Input: "assign", From: map[string]string{"issue_key": "create.key"}, Needs: []string{"create"}},
		{ID: "tell", Title: "Write to the channel", Function: "tracker.post_message", Input: "tell", Render: map[string]string{"text": tellThem}, Reads: []string{"create.key"}, Needs: []string{"create"}}}
	if edit != nil {
		edit(steps)
	}
	e.does(t, steps)
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("enter: %d %s", code, raw)
	}
	agreed := map[string]any{"get_issue": map[string]any{}}
	for _, s := range steps {
		agreed[strings.TrimPrefix(s.Function, "tracker.")] = map[string]any{"mode": "approval"}
	}
	if code, _, raw = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": agreed}); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
	return e, rec
}

type laterDoc struct {
	Fingerprint string
	Steps       []struct {
		ID, State, Reason, Detail string
		Args                      map[string]string
		Later                     []driver.LaterValue
		Change                    *integration.Change
	}
}

func (e *changeEnv) question(t *testing.T, id string) (string, laterDoc) {
	t.Helper()
	w, _ := e.wait(t, id)
	code, raw := rawCall(t, e.env, "GET", "/v1/waits/"+w, "alice", nil)
	var d laterDoc
	if err := json.Unmarshal([]byte(raw), &d); err != nil || code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	return w, d
}

func (e *changeEnv) agree(t *testing.T, w, fingerprint string, steps ...string) {
	t.Helper()
	body := map[string]any{"decision": "approve", "fingerprint": fingerprint}
	if steps != nil {
		body["steps"] = steps
	}
	if code, raw := rawCall(t, e.env, "POST", "/v1/waits/"+w+"/resolve", "alice", body); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
}

func (e *changeEnv) states(t *testing.T, id string) string {
	t.Helper()
	return e.one(t, `SELECT string_agg(step || '=' || state || CASE WHEN reason <> '' THEN '/' || reason || ':' || detail ELSE '' END, ' ' ORDER BY idx) FROM drafts WHERE run_id = $1`, id)
}

// The second standard of spec 034: the number of the issue comes from the answer of the system, never from the model.
func TestStepTakesAValue(t *testing.T) {
	e, rec := valuesEnv(t, nil)
	e.srv.SetAnswer("create_issue", `{"issue":{"key":"OPS-412","url":"https://tracker.example.com/OPS-412"}}`)
	id := e.event(t, "OPS-1", origin)
	w, d := e.question(t, id)
	if len(d.Steps) != 3 || len(d.Steps[1].Later) != 1 || len(d.Steps[2].Later) != 1 {
		t.Fatalf("the question: %+v", d)
	}
	mark := d.Steps[1].Later[0].Mark
	if d.Steps[1].Args["issue_key"] != mark || d.Steps[2].Args["text"] != "We have "+mark+": No metrics" || d.Steps[1].Later[0].Step != "create" ||
		d.Steps[1].Change.Target != "" || d.Steps[1].Change.TargetFrom != "create.key" || d.Steps[2].Change.Recipient != "c1" {
		t.Errorf("what is to come is not said: %+v", d.Steps)
	}
	e.agree(t, w, d.Fingerprint)
	if st, text := e.done(t, id); st != "ok" {
		t.Fatalf("%s %s: %s", st, text, e.states(t, id))
	}
	want := "create_issue {\"summary\":\"No metrics\"}\nassign_issue {\"issue_key\":\"OPS-412\"}\npost_message {\"channel_id\":\"c1\",\"text\":\"We have OPS-412: No metrics\"}"
	if got := rec.take(); !sameCalls(got, want) {
		t.Errorf("sent:\n%s\nwant:\n%s", got, want)
	}
	// what was agreed to stays beside what went, and the change is kept with its true target
	if s := e.one(t, `SELECT (action ->> 'issue_key') || ' ' || (sent ->> 'issue_key') FROM drafts WHERE run_id = $1 AND step = 'assign'`, id); s != mark+" OPS-412" {
		t.Errorf("kept: %s", s)
	}
	if s := e.one(t, `SELECT target FROM tool_changes WHERE run_id = $1 AND function = 'assign_issue'`, id); s != "OPS-412" {
		t.Errorf("the target of the change: %s", s)
	}
	if code, doc := rawCall(t, e.env, "GET", "/v1/runs/"+id, "alice", nil); code != 200 || strings.Contains(doc, "charter-value-") || !strings.Contains(doc, `We have OPS-412`) {
		t.Errorf("the run: %d %s", code, doc)
	}
}

// sameCalls compares calls whatever the order of their arguments.
func sameCalls(a, b string) bool {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		fx, ax, _ := strings.Cut(x[i], " ")
		fy, ay, _ := strings.Cut(y[i], " ")
		var mx, my any
		if fx != fy || json.Unmarshal([]byte(ax), &mx) != nil || json.Unmarshal([]byte(ay), &my) != nil || fmt.Sprint(mx) != fmt.Sprint(my) {
			return false
		}
	}
	return true
}

// A value that did not come, or could not go into another change, keeps the steps that need it back; the rest goes on.
func TestStepValueUnfit(t *testing.T) {
	e, rec := valuesEnv(t, nil)
	for name, c := range map[string]struct{ answer, states, sent string }{
		"none":         {`{"issue":{"id":7}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
		"a list":       {`{"issue":{"key":["OPS-1"]}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
		"long":         {`{"issue":{"key":"` + strings.Repeat("x", 501) + `"}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
		"two lines":    {`{"issue":{"key":"OPS-1\n@all come"}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
		"turned round": {`{"issue":{"key":"OPS\u202e1"}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
		// a path is no name of a thing to change, and may stand in a text
		"a path":       {`{"issue":{"key":"../admin"}}`, "assign=skipped/value:create tell=done", "create_issue post_message"},
		"not created":  {`{"error":"no such project"}`, "assign=skipped/needs:create tell=skipped/needs:create", "create_issue"},
		"large number": {`{"issue":{"key":12345678901234567890}}`, "assign=skipped/value:create tell=skipped/value:create", "create_issue"},
	} {
		e.srv.SetAnswer("create_issue", c.answer)
		id := e.event(t, "OPS-1", origin)
		w, d := e.question(t, id)
		e.agree(t, w, d.Fingerprint)
		e.done(t, id)
		_, got, _ := strings.Cut(e.states(t, id), " ")
		var fns []string
		for _, l := range strings.Split(rec.take(), "\n") {
			fn, _, _ := strings.Cut(l, " ")
			fns = append(fns, fn)
		}
		if got != c.states || strings.Join(fns, " ") != c.sent {
			t.Errorf("%s: %s; sent %v", name, got, fns)
		}
	}
}

// What a person leaves out takes with it what needs it.
func TestStepValueUnticked(t *testing.T) {
	e, _ := valuesEnv(t, nil)
	id := e.event(t, "OPS-1", origin)
	w, _ := e.question(t, id)
	code, raw := rawCall(t, e.env, "POST", "/v1/waits/"+w+"/preview", "alice", map[string]any{"steps": []string{"assign", "tell"}})
	var d laterDoc
	_ = json.Unmarshal([]byte(raw), &d)
	if code != 200 || d.Steps[1].State != "declined" || d.Steps[1].Detail != "create" || d.Steps[2].Reason != "needs" {
		t.Errorf("%d %s", code, raw)
	}
}

// The guard holds whatever a package says: a value never says who gets a message, and what is changed only when it was
// created in the same system.
func TestStepValueRefused(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(s []run.ActionStep)
		want string
	}{
		"who gets it": {func(s []run.ActionStep) {
			s[2].From = map[string]string{"channel_id": "create.key"}
		}, "says who gets the message"},
		"who gets it by a template": {func(s []run.ActionStep) {
			s[2].Render = map[string]string{"channel_id": "{{ .steps.create.answer.key }}"}
		}, "says who gets the message"},
		"a field nobody named": {func(s []run.ActionStep) { s[1].From = map[string]string{"issue_key": "create.secret"} }, "has no value secret"},
		"not what was created": {func(s []run.ActionStep) { s[1].From = map[string]string{"issue_key": "create.url"} }, "just created"},
		"a piece of a target": {func(s []run.ActionStep) {
			s[1].From, s[1].Reads, s[1].Render = nil, []string{"create.key"}, map[string]string{"issue_key": "X{{ .steps.create.answer.key }}"}
		}, "just created"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := valuesEnv(t, c.edit)
			id := e.event(t, "OPS-1", origin)
			e.question(t, id)
			if got := e.one(t, `SELECT string_agg(detail, ' ') FROM drafts WHERE run_id = $1 AND state = 'refused'`, id); !strings.Contains(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// A step that went before the question has its value in it: people see the value and agree to it.
func TestStepValueBeforeTheQuestion(t *testing.T) {
	e, rec := valuesEnv(t, func(s []run.ActionStep) {
		s[0] = run.ActionStep{ID: "create", Title: "Assign", Function: "tracker.assign_issue", Input: "assign"}
		s[1] = run.ActionStep{ID: "other", Title: "Nothing", Function: "tracker.assign_issue", Input: "nothing"}
	})
	ctx := tenant.Background()
	file := strings.Replace(e.file, `target: issue_key, expect: "$.key"}`, `target: issue_key, expect: "$.key", answer: {key: {path: "$.key"}}}`, 1)
	if _, err := integration.Apply(ctx, e.pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	code, v, body := e.do(t, "GET", at, "alice", nil)
	if code != 200 {
		t.Fatal(body)
	}
	if code, _, body = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{},
		"assign_issue": map[string]any{"mode": "auto"}, "post_message": map[string]any{"mode": "approval"}}}); code != 200 {
		t.Fatal(body)
	}
	id := e.event(t, "made up", origin)
	w, d := e.question(t, id)
	if d.Steps[0].State != "done" || d.Steps[2].State != "waiting" || len(d.Steps[2].Later) != 0 || d.Steps[2].Args["text"] != "We have OPS-1: No metrics" {
		t.Fatalf("the question: %+v", d.Steps)
	}
	e.agree(t, w, d.Fingerprint)
	if st, text := e.done(t, id); st != "ok" || !strings.Contains(rec.take(), "We have OPS-1: No metrics") {
		t.Errorf("%s %s: %s", st, text, e.states(t, id))
	}
}

// A step tried again gets the same value, and what gave it is not made again.
func TestStepValueTriedAgain(t *testing.T) {
	e, rec := valuesEnv(t, nil)
	e.srv.SetAnswer("create_issue", `{"issue":{"key":412}}`)
	rec.lose = "assign_issue"
	id := e.event(t, "OPS-1", origin)
	w, d := e.question(t, id)
	e.agree(t, w, d.Fingerprint)
	st, text := e.done(t, id)
	// the number goes as text: the function takes text there
	want := "create_issue {\"summary\":\"No metrics\"}\nassign_issue {\"issue_key\":\"412\"}\npost_message {\"channel_id\":\"c1\",\"text\":\"We have 412: No metrics\"}"
	if got := rec.take(); st != "ok" || !sameCalls(got, want) {
		t.Errorf("%s %s, sent:\n%s", st, text, got)
	}
}
