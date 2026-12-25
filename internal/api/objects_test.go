package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const briefSchema = `{"type":"object","additionalProperties":false,"required":["work","trigger"],"properties":{
  "work":{"type":"string","title":"Work","description":"What job does the agent do?"},
  "trigger":{"type":"string","title":"Trigger","description":"What starts it?"}}}`

func setupObjects(t *testing.T, outputs ...string) (env, *api.Server) {
	return setupObjectsWith(t, nil, outputs...)
}

// setupObjectsWith is setupObjects with groups on the web message source.
func setupObjectsWith(t *testing.T, groups []string, outputs ...string) (env, *api.Server) {
	t.Helper()
	pool := testdb.New(t)
	p := run.Package{
		Scenarios: map[string]run.Scenario{"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: "message", Source: "requests"}}}},
		Object: &run.ObjectSpec{Schema: briefSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb, Groups: groups}}}},
	}
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: "builder", Team: "platform"}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	testdb.OpenAgent(t, pool, "builder")
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: outputs})
	// the builder publishes packages of its objects (@publish), as in an installation
	eng, err := run.New(pool, drv, run.Config{FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond, ScheduleInterval: -1,
		Packages: &publish.Publisher{Pool: pool}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	// alice and bob are people with accounts and sessions; their "tokens" stand for those sessions
	people := map[string]string{}
	for _, p := range []string{"alice", "bob"} {
		people[p+"-token"] = testdb.Session(t, pool, testdb.Account(t, pool, "https://idp.example", "sub-"+p, p))
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	s := &api.Server{Pool: pool, Engine: eng, Tokens: map[string]string{"alice-token": "alice", "bob-token": "bob", "platform-token": "ops", "hook-token": "hook"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default(), OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(func() { s.StopStreams(); srv.Close() })
	return env{srv: srv, pool: pool, ch: ch, s: s, people: people}, s
}

type sse struct {
	id, event, data string
}

// stream reads server-sent events into a channel until the stream ends.
func stream(t *testing.T, e env, path, token string, header map[string]string) <-chan sse {
	t.Helper()
	ctx, cancel := context.WithCancel(tenant.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+path, nil)
	authorize(e, req, token)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	out := make(chan sse, 100)
	go func() {
		defer resp.Body.Close()
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var cur sse
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if cur.event != "" {
					out <- cur
				}
				cur = sse{}
			case strings.HasPrefix(line, "id: "):
				cur.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				cur.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				cur.data = line[6:]
			}
		}
	}()
	return out
}

// until reads events until one of the type arrives and returns the types seen.
func until(t *testing.T, c <-chan sse, typ string, match func(sse) bool) []sse {
	t.Helper()
	var seen []sse
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev, ok := <-c:
			if !ok {
				t.Fatalf("stream ended waiting for %s, seen %v", typ, seen)
			}
			seen = append(seen, ev)
			if ev.event == typ && (match == nil || match(ev)) {
				return seen
			}
		case <-deadline:
			t.Fatalf("timeout waiting for %s, seen %v", typ, seen)
		}
	}
}

func TestObjectsOverHTTP(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"Noted. What starts it?","state_ops":[{"op":"set","field":"work","value":"triage alerts"}]}`)

	if code, me := call(t, e, http.MethodGet, "/v1/me", "alice-token", nil); code != http.StatusOK || me["person"] != "alice" || me["platform"] != false {
		t.Fatalf("me: %d %v", code, me)
	}
	code, obj := call(t, e, http.MethodPost, "/v1/agents/builder/objects", "alice-token",
		map[string]any{"connection": "platform", "title": "New agent", "attrs": map[string]any{"team": "sre"}})
	if code != http.StatusCreated || obj["stage"] != "request" {
		t.Fatalf("create: %d %v", code, obj)
	}
	id := obj["id"].(string)
	fields := obj["fields"].([]any)
	if fields[0].(map[string]any)["question"] != "What job does the agent do?" {
		t.Fatalf("fields %v", fields)
	}

	// bob has no role: the object does not exist for him; the platform sees it
	if code, out := call(t, e, http.MethodGet, "/v1/objects/"+id, "bob-token", nil); code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("bob: %d %v", code, out)
	}
	if code, _ := call(t, e, http.MethodGet, "/v1/objects/"+id, "platform-token", nil); code != http.StatusOK {
		t.Fatalf("platform: %d", code)
	}
	if code, out := call(t, e, http.MethodGet, "/v1/agents/builder/objects", "bob-token", nil); code != http.StatusOK || len(out["objects"].([]any)) != 0 {
		t.Fatalf("bob's list: %d %v", code, out)
	}

	events := stream(t, e, fmt.Sprintf("/v1/objects/%s/events?after=%v", id, obj["last_seq"]), "alice-token", nil)

	code, opened := call(t, e, http.MethodPost, "/v1/objects/"+id+"/conversations", "alice-token", map[string]any{"title": "start"})
	if code != http.StatusCreated {
		t.Fatalf("open: %d %v", code, opened)
	}
	conv := opened["conversation"].(map[string]any)["id"].(string)
	if text := opened["message"].(map[string]any)["text"].(string); !strings.Contains(text, "What job does the agent do?") {
		t.Fatalf("opener %q", text)
	}

	code, said := call(t, e, http.MethodPost, "/v1/objects/"+id+"/conversations/"+conv+"/messages", "alice-token",
		map[string]any{"message_id": "m1", "text": "it triages alerts"})
	if code != http.StatusAccepted || said["duplicate"] != false {
		t.Fatalf("say: %d %v", code, said)
	}

	seen := until(t, events, "run", func(ev sse) bool { return strings.Contains(ev.data, `"done"`) })
	var types []string
	for _, ev := range seen {
		types = append(types, ev.event)
	}
	want := "conversation message message run message run state message run"
	if strings.Join(types, " ") != want {
		t.Fatalf("events %v", types)
	}
	var state struct {
		Changed []string       `json:"changed"`
		Values  map[string]any `json:"values"`
		Missing []string       `json:"missing"`
	}
	for _, ev := range seen {
		if ev.event == "state" {
			_ = json.Unmarshal([]byte(ev.data), &state)
		}
	}
	if state.Values["work"] != "triage alerts" || len(state.Missing) != 1 || state.Missing[0] != "trigger" {
		t.Fatalf("state event %+v", state)
	}

	code, msgs := call(t, e, http.MethodGet, "/v1/objects/"+id+"/conversations/"+conv+"/messages", "alice-token", nil)
	if list := msgs["messages"].([]any); code != http.StatusOK || len(list) != 3 || list[2].(map[string]any)["text"] != "Noted. What starts it?" {
		t.Fatalf("messages: %d %v", code, msgs)
	}

	// an edit based on an old rev of the same field conflicts
	code, out := call(t, e, http.MethodPatch, "/v1/objects/"+id+"/state", "alice-token",
		map[string]any{"fields": map[string]any{"work": map[string]any{"value": "mine", "rev": 0}}})
	if code != http.StatusConflict || out["code"] != "field_conflict" || out["current"] != "triage alerts" {
		t.Fatalf("conflict: %d %v", code, out)
	}
	code, out = call(t, e, http.MethodPatch, "/v1/objects/"+id+"/state", "alice-token",
		map[string]any{"fields": map[string]any{"trigger": map[string]any{"value": 1}}})
	if code != http.StatusUnprocessableEntity || out["code"] != "invalid" {
		t.Fatalf("invalid: %d %v", code, out)
	}

	// only an owner changes roles
	members := []map[string]any{{"person": "alice", "role": "owner"}, {"person": "bob", "role": "member"}}
	if code, _ := call(t, e, http.MethodPut, "/v1/objects/"+id+"/members", "alice-token", members); code != http.StatusOK {
		t.Fatalf("members: %d", code)
	}
	if code, _ := call(t, e, http.MethodPut, "/v1/objects/"+id+"/members", "bob-token", members); code != http.StatusForbidden {
		t.Fatalf("bob changes roles: %d", code)
	}
	if code, _ := call(t, e, http.MethodDelete, "/v1/objects/"+id, "alice-token", nil); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	if code, out := call(t, e, http.MethodPost, "/v1/objects/"+id+"/conversations", "alice-token", nil); code != http.StatusConflict || out["code"] != "archived" {
		t.Fatalf("conversation on archived: %d %v", code, out)
	}
}

// A reconnecting client continues after Last-Event-ID; one that needs events no longer kept gets reset.
func TestObjectEventsResume(t *testing.T) {
	e, _ := setupObjects(t)
	_, obj := call(t, e, http.MethodPost, "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform"})
	id := obj["id"].(string)
	call(t, e, http.MethodPatch, "/v1/objects/"+id, "alice-token", map[string]any{"title": "renamed"})

	evs := stream(t, e, "/v1/objects/"+id+"/events?after=0", "alice-token", map[string]string{"Last-Event-ID": "1"})
	got := until(t, evs, "object", nil)
	if got[0].id != "2" || !strings.Contains(got[0].data, "renamed") {
		t.Fatalf("resume: %+v", got)
	}

	if _, err := e.pool.Exec(tenant.Background(), `DELETE FROM object_events WHERE object_id = $1 AND seq = 1`, id); err != nil {
		t.Fatal(err)
	}
	evs = stream(t, e, "/v1/objects/"+id+"/events?after=0", "alice-token", nil)
	if got := until(t, evs, "reset", nil); len(got) != 1 {
		t.Fatalf("reset: %+v", got)
	}
}

// Rating an answer over HTTP: a person who may talk rates, gets their rating and the polarity back and
// sees the rating on the answer; a token, a person without a role and a person outside the group of
// the source are turned away; a person's message and a wrong value are refused.
func TestRateOverHTTP(t *testing.T) {
	p := newIDP(t)
	p.groups["jane.doe"] = []string{"agent-builders"}
	base, _ := setupObjectsWith(t, []string{"agent-builders"}, `{"reply":"ok"}`)
	e := withOIDC(t, base, p)
	jane, john, mike := login(t, e, p, "jane.doe", "/"), login(t, e, p, "john.roe", "/"), login(t, e, p, "mike.poe", "/")

	_, obj := jane.do(t, "POST", "/v1/agents/builder/objects", map[string]any{"connection": "platform"}, true)
	id := obj["id"].(string)
	if code, out := jane.do(t, "PUT", "/v1/objects/"+id+"/members", []map[string]any{{"person": "jane.doe", "role": "owner"}, {"person": "john.roe", "role": "member"}}, true); code != http.StatusOK {
		t.Fatalf("members: %d %v", code, out)
	}
	_, conv := jane.do(t, "POST", "/v1/objects/"+id+"/conversations", map[string]any{}, true)
	cid := conv["conversation"].(map[string]any)["id"].(string)
	msgs := "/v1/objects/" + id + "/conversations/" + cid + "/messages"
	if code, _ := jane.do(t, "POST", msgs, map[string]any{"message_id": "m1", "text": "hi"}, true); code != http.StatusAccepted {
		t.Fatalf("say: %d", code)
	}
	var answer, asked float64
	deadline := time.Now().Add(10 * time.Second)
	for answer == 0 && time.Now().Before(deadline) {
		_, out := jane.do(t, "GET", msgs, nil, false)
		for _, m := range out["messages"].([]any) {
			m := m.(map[string]any)
			if m["role"] == "user" {
				asked = m["seq"].(float64)
			}
			if m["role"] == "agent" && m["run_id"] != nil && m["status"] == "done" {
				answer = m["seq"].(float64)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if answer == 0 {
		t.Fatal("no answer")
	}
	rating := fmt.Sprintf("%s/%d/rating", msgs, int(answer))

	code, out := jane.do(t, "PUT", rating, map[string]any{"value": "down"}, true)
	if code != http.StatusOK || out["rating"] != "down" || out["polarity"] != "negative" {
		t.Fatalf("rate: %d %v", code, out)
	}
	_, list := jane.do(t, "GET", msgs, nil, false)
	for _, m := range list["messages"].([]any) {
		if m := m.(map[string]any); m["seq"].(float64) == answer && m["rating"] != "down" {
			t.Fatalf("own rating on the answer: %v", m)
		}
	}
	if code, out := jane.do(t, "PUT", rating, map[string]any{"value": nil}, true); code != http.StatusOK || out["rating"] != nil || out["polarity"] != nil {
		t.Fatalf("take back: %d %v", code, out)
	}
	if code, out := jane.do(t, "PUT", rating, map[string]any{"value": "meh"}, true); code != http.StatusBadRequest || out["code"] != "bad_value" {
		t.Fatalf("bad value: %d %v", code, out)
	}
	if code, out := jane.do(t, "PUT", fmt.Sprintf("%s/%d/rating", msgs, int(asked)), map[string]any{"value": "up"}, true); code != http.StatusConflict || out["code"] != "not_rated" {
		t.Fatalf("a person's message: %d %v", code, out)
	}
	if code, _ := john.do(t, "PUT", rating, map[string]any{"value": "up"}, true); code != http.StatusForbidden {
		t.Fatalf("outside the group: %d", code)
	}
	if code, _ := mike.do(t, "PUT", rating, map[string]any{"value": "up"}, true); code != http.StatusNotFound {
		t.Fatalf("without a role: %d", code)
	}
	if code, out := call(t, e, http.MethodPut, rating, "platform-token", map[string]any{"value": "up"}); code != http.StatusForbidden || out["code"] != "forbidden" {
		t.Fatalf("token: %d %v", code, out)
	}
}

// Answers go through the API: a person with a role writes them, the platform without one sees the questions and
// does not answer, whoever sees no object learns nothing of it.
func TestAnswerQuestionsOverHTTP(t *testing.T) {
	e, s := setupObjects(t)
	p := run.Package{
		Scenarios: map[string]run.Scenario{
			"intake": {Name: "intake", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
				OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
				Triggers: []run.Trigger{{Type: "message", Source: "requests"}}},
			"build": {Name: "build", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
				OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
				Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}}, Object: &run.ScenarioObject{Label: "Build"}}},
		Object: &run.ObjectSpec{Schema: briefSchema, Stages: []run.Stage{{ID: "request", Title: "Request"}, {ID: "done", Title: "Done"}},
			Actions: []run.ObjectAction{{Scenario: "build", Label: "Build", Checks: "{{if not .state.trigger}}no trigger{{end}}"}},
			Transitions: []run.TransitionView{{From: "request", To: "done", Checks: "{{if not .ran.build}}not built{{end}}",
				Prepare: &run.PrepareSpec{Label: "Prepare", Steps: []run.PrepareStep{{Scenario: "build", Label: "Building"}},
					Questions: `[{"id": "q1", "text": "What starts it?", "answer": {{json (or .state.trigger "")}}, "write": {"field": "trigger"}}]`}}}},
		Connections: map[string]run.Connection{"platform": {Name: "platform", Scenarios: []string{"intake"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"requests": {Receiver: run.ReceiverWeb}}}},
	}
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), s.Pool, registry.Agent{Name: "builder", Team: "platform"}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}
	code, obj := call(t, e, "POST", "/v1/agents/builder/objects", "alice-token", json.RawMessage(`{"connection":"platform","title":"a"}`))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, obj)
	}
	path := "/v1/objects/" + obj["id"].(string) + "/answers"
	body := `{"to":"done","rev":0,"answers":{"q1":{"text":"a new alert"}}}`
	for name, c := range map[string]struct {
		token, body string
		code        int
	}{
		"another person":            {"bob-token", body, http.StatusNotFound},
		"the platform, no role":     {"platform-token", body, http.StatusForbidden},
		"no transition named":       {"alice-token", `{"rev":0}`, http.StatusBadRequest},
		"nothing said":              {"alice-token", `{"to":"done","rev":0,"answers":{}}`, http.StatusUnprocessableEntity},
		"a question of nobody":      {"alice-token", `{"to":"done","rev":0,"answers":{"q9":{"text":"x"}}}`, http.StatusConflict},
		"a stage without questions": {"alice-token", `{"to":"request","rev":0,"answers":{"q1":{"text":"x"}}}`, http.StatusNotFound},
	} {
		if code, got := call(t, e, "POST", path, c.token, json.RawMessage(c.body)); code != c.code {
			t.Errorf("%s: %d %v, want %d", name, code, got, c.code)
		}
	}
	code, got := call(t, e, "POST", path, "alice-token", json.RawMessage(body))
	if code != http.StatusOK || got["left"] != float64(0) || got["refused"] == nil {
		t.Fatalf("answer: %d %v", code, got)
	}
	if code, got := call(t, e, "POST", path, "alice-token", json.RawMessage(body)); code != http.StatusConflict || got["code"] != "question_closed" || len(got["questions"].([]any)) != 1 {
		t.Fatalf("again: %d %v", code, got)
	}
}
