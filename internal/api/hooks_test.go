package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// republish applies a second version with connections over the one setup applied.
func republish(t *testing.T, e env, p run.Package) {
	t.Helper()
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}
}

func TestHookByConnection(t *testing.T) {
	e := setup(t, advise, `{"verdict":"noise"}`)
	scn := advise
	scn.Triggers = []run.Trigger{{Type: "event", Source: "alerts"}, {Type: "event", Source: "tickets"}}
	republish(t, e, run.Package{
		Scenarios: map[string]run.Scenario{"triage": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive,
			Channels: map[string]string{"reply": "chan-sre"},
			Triggers: map[string]run.ConnectionTrigger{"alerts": {Receiver: "alertmanager"}}}},
	})

	code, out := call(t, e, "POST", "/v1/hooks/alert-triage/sre/alerts", "kestra-token", json.RawMessage(webhook))
	if code != http.StatusAccepted {
		t.Fatalf("hook: %d %v", code, out)
	}
	runs := out["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("one firing alert, one run: %v", runs)
	}
	id := runs[0].(map[string]any)["run_id"].(string)
	if status := waitStatus(t, e, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	if p, _ := e.ch.LastPost(); p.Target.Channel != "chan-sre" {
		t.Fatalf("answer target: %+v", p.Target)
	}
	var trig, conn string
	_ = e.pool.QueryRow(tenant.Background(), `SELECT envelope -> 'trigger' ->> 'source', connection FROM runs WHERE id = $1`, id).Scan(&trig, &conn)
	if trig != "alerts" || conn != "sre" {
		t.Fatalf("envelope source %q, connection %q", trig, conn)
	}

	// the scenario knows "tickets", but this team did not bind it
	if code, out := call(t, e, "POST", "/v1/hooks/alert-triage/sre/tickets", "kestra-token", map[string]any{"labels": map[string]any{}}); code != http.StatusNotFound {
		t.Fatalf("unbound source: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/hooks/alert-triage/nope/alerts", "kestra-token", json.RawMessage(webhook)); code != http.StatusNotFound {
		t.Fatalf("unknown connection: %d", code)
	}
	if code, _ := call(t, e, "POST", "/v1/hooks/alert-triage/sre/alerts", "", json.RawMessage(webhook)); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
}

func TestCallWaitsForOutput(t *testing.T) {
	e := setup(t, advise, `{"verdict":"real"}`)
	callable := advise
	callable.Triggers = []run.Trigger{{Type: "call", Source: "agents"}}
	republish(t, e, run.Package{
		Scenarios:   map[string]run.Scenario{"triage": callable, "quiet": advise},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage", "quiet"}, Status: run.ConnActive}},
	})
	code, out := call(t, e, "POST", "/v1/agents/alert-triage/scenarios/triage/call?connection=sre&wait=30s", "cli-token",
		map[string]any{"labels": map[string]any{"alertname": "DiskFull"}})
	if code != http.StatusOK || out["status"] != run.StatusOK || out["output"].(map[string]any)["verdict"] != "real" {
		t.Fatalf("call: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", "/v1/agents/alert-triage/scenarios/quiet/call?connection=sre", "cli-token",
		map[string]any{"labels": map[string]any{}}); code != http.StatusConflict {
		t.Fatalf("scenario without a call trigger: %d %v", code, out)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/alert-triage/scenarios/triage/call", "cli-token", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("no connection: %d", code)
	}
}

// The old launch path checks the connection once the package declares connections.
func TestLaunchChecksConnection(t *testing.T) {
	e := setup(t, advise, `{"verdict":"noise"}`)
	republish(t, e, run.Package{
		Scenarios:   map[string]run.Scenario{"triage": advise},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnPaused}},
	})
	if code, out := launch(t, e, "kestra-token"); code != http.StatusConflict {
		t.Fatalf("paused connection: %d %v", code, out)
	}
}

func TestConversationAccess(t *testing.T) {
	e := setup(t, advise, `{"reply":"hi"}`)
	talk := run.Scenario{Name: "talk", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "thread",
		Triggers: []run.Trigger{{Type: "message", Source: "chat"}}}
	republish(t, e, run.Package{
		Scenarios: map[string]run.Scenario{"talk": talk},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"chat": {Users: []string{"jane.doe"}}}}},
	})
	msg := func(author string) map[string]any {
		return map[string]any{"conversation": "th1", "message_id": "p-" + author, "author": author, "text": "hello",
			"reply": map[string]string{"channel": "c1", "thread": "th1"}}
	}
	if code, out := call(t, e, "POST", "/v1/conversations/alert-triage/sre/chat", "kestra-token", msg("stranger")); code != http.StatusForbidden {
		t.Fatalf("stranger: %d %v", code, out)
	}
	code, out := call(t, e, "POST", "/v1/conversations/alert-triage/sre/chat", "kestra-token", msg("jane.doe"))
	if code != http.StatusAccepted {
		t.Fatalf("allowed author: %d %v", code, out)
	}
	if status := waitStatus(t, e, out["run_id"].(string)); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	if p, _ := e.ch.LastPost(); p.Target.Thread != "th1" {
		t.Fatalf("answer target: %+v", p.Target)
	}
	if code, _ := call(t, e, "POST", "/v1/conversations/alert-triage/sre/chat", "kestra-token", map[string]any{"text": "x"}); code != http.StatusBadRequest {
		t.Fatalf("missing fields: %d", code)
	}
}

// A source that names the object and puts the id of the press in the body: a second delivery of the
// same body is no new run, a new press is, whatever became of the last run.
func TestHookPressID(t *testing.T) {
	e := setup(t, advise, `{"verdict":"noise"}`, `{"verdict":"noise"}`, `{"verdict":"noise"}`)
	scn := advise
	scn.Triggers = []run.Trigger{{Type: "event", Source: "button"}}
	republish(t, e, run.Package{
		Scenarios: map[string]run.Scenario{"triage": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnActive,
			Channels: map[string]string{"reply": "chan-sre"},
			Triggers: map[string]run.ConnectionTrigger{"button": {Receiver: "raw"}}}},
	})
	press := func(id string) {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/hooks/alert-triage/sre/button",
			strings.NewReader(`{"issue":"DOC-1","press_id":"`+id+`"}`))
		req.Header.Set("Authorization", "Bearer kestra-token")
		req.Header.Set("X-Charter-Object-Key", "DOC-1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
			t.Fatalf("hook: %d", resp.StatusCode)
		}
	}
	counted := func() int {
		t.Helper()
		var n int
		waitFor := time.Now().Add(20 * time.Second)
		for time.Now().Before(waitFor) {
			var open int
			_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FILTER (WHERE state <> 'done'),
				count(*) FILTER (WHERE status <> 'skipped') FROM runs WHERE object_key = 'DOC-1'`).Scan(&open, &n)
			if open == 0 {
				return n
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("runs did not finish")
		return 0
	}
	press("p1")
	press("p1")
	if n := counted(); n != 1 {
		t.Fatalf("the same body twice: %d runs that are not skipped, want 1", n)
	}
	press("p2")
	if n := counted(); n != 2 {
		t.Fatalf("a new press: %d runs that are not skipped, want 2", n)
	}
}

// One event in two connections of an agent runs in each (spec 017): the delivery and the
// idempotency of one connection do not swallow the other; a repeat in a connection is its own.
func TestHookTwoConnections(t *testing.T) {
	e := setup(t, advise, `{"verdict":"noise"}`, `{"verdict":"noise"}`)
	scn := advise
	scn.Triggers = []run.Trigger{{Type: "event", Source: "button"}}
	conn := func(name string) run.Connection {
		return run.Connection{Name: name, Scenarios: []string{"triage"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"button": {Receiver: "raw"}}}
	}
	republish(t, e, run.Package{
		Scenarios:   map[string]run.Scenario{"triage": scn},
		Connections: map[string]run.Connection{"sre": conn("sre"), "ops": conn("ops")},
	})
	hook := func(connection string) (runID string, duplicate bool) {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/hooks/alert-triage/"+connection+"/button",
			strings.NewReader(`{"issue":"DOC-1"}`))
		req.Header.Set("Authorization", "Bearer kestra-token")
		req.Header.Set("X-Charter-Object-Key", "DOC-1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out struct {
			Runs []struct {
				RunID     string `json:"run_id"`
				Duplicate bool   `json:"duplicate"`
			} `json:"runs"`
			RunID     string `json:"run_id"`
			Duplicate bool   `json:"duplicate"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
			t.Fatalf("hook %s: %d", connection, resp.StatusCode)
		}
		if len(out.Runs) > 0 {
			return out.Runs[0].RunID, out.Runs[0].Duplicate
		}
		return out.RunID, out.Duplicate
	}
	sre, dup := hook("sre")
	if dup || sre == "" {
		t.Fatalf("sre: %q duplicate %v", sre, dup)
	}
	ops, dup := hook("ops")
	if dup || ops == "" || ops == sre {
		t.Fatalf("ops: %q duplicate %v, sre %q", ops, dup, sre)
	}
	for _, id := range []string{sre, ops} {
		if status := waitStatus(t, e, id); status == run.StatusSkipped {
			t.Fatalf("run %s skipped", id)
		}
	}
	again, dup := hook("ops")
	if !dup || again != ops {
		t.Fatalf("a repeat in ops: %q duplicate %v, want %q", again, dup, ops)
	}
}

// A hook to scenarios one of which works on the object its key names refuses the whole batch without
// the key, before any run; a call with the key finds the object (spec 017).
func TestHookObjectKey(t *testing.T) {
	e := setup(t, advise, `{"verdict":"a"}`, `{"verdict":"b"}`, `{"verdict":"c"}`)
	plain := advise
	plain.Triggers = []run.Trigger{{Type: "event", Source: "button"}}
	keyed := plain
	keyed.Name, keyed.Memory = "keyed", "object"
	keyed.Triggers = []run.Trigger{{Type: "event", Source: "button"}, {Type: "call", Source: "agents"}}
	keyed.Object = &run.ScenarioObject{Writes: []string{"notes"}}
	republish(t, e, run.Package{
		Scenarios: map[string]run.Scenario{"plain": plain, "keyed": keyed},
		Object:    &run.ObjectSpec{Schema: `{"type":"object","properties":{"notes":{"type":"string"}}}`},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"plain", "keyed"}, Status: run.ConnActive,
			Triggers: map[string]run.ConnectionTrigger{"button": {Receiver: "raw"}}}},
	})
	post := func(path, key string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(`{"issue":"DOC-1"}`))
		req.Header.Set("Authorization", "Bearer kestra-token")
		if key != "" {
			req.Header.Set("X-Charter-Object-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	count := func() int {
		var n int
		_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM runs WHERE scenario IN ('plain', 'keyed')`).Scan(&n)
		return n
	}
	if code, out := post("/v1/hooks/alert-triage/sre/button", ""); code != http.StatusBadRequest || count() != 0 {
		t.Fatalf("no key: %d %v, %d runs", code, out, count())
	}
	if code, out := post("/v1/hooks/alert-triage/sre/button", "DOC-1"); code != http.StatusAccepted || count() != 2 {
		t.Fatalf("with the key: %d %v", code, out)
	}
	if code, out := post("/v1/agents/alert-triage/scenarios/keyed/call?connection=sre", ""); code != http.StatusBadRequest {
		t.Fatalf("a call without the key: %d %v", code, out)
	}
	code, out := post("/v1/agents/alert-triage/scenarios/keyed/call?connection=sre", "DOC-1")
	if code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("a call with the key: %d %v", code, out)
	}
	var objects, keyedRuns int
	_ = e.pool.QueryRow(tenant.Background(), `SELECT count(DISTINCT object_id), count(*) FROM runs WHERE scenario = 'keyed'`).Scan(&objects, &keyedRuns)
	if objects != 1 || keyedRuns != 2 {
		t.Fatalf("the hook and the call find one object: %d objects, %d runs", objects, keyedRuns)
	}
}
