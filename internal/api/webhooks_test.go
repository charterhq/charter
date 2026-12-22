package api_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const hookBase = "/v1/agents/alert-triage/webhooks/desk/tickets"

// ticketMap reads the events of a made-up tracker.
func ticketMap(t *testing.T) *eventmap.Spec {
	t.Helper()
	var s eventmap.Spec
	if err := json.Unmarshal([]byte(`{
		"when": [{"all": [{"path": "$.kind", "in": ["status"]}]}],
		"input": {"key": {"path": "$.ticket.key"}, "status": {"path": "$.ticket.status"}},
		"object_key": [{"path": "$.ticket.key"}],
		"delivery_id": [{"header": "X-Delivery"}]}`), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// setupWebhook is a core with an agent whose connection desk takes tickets by a webhook.
func setupWebhook(t *testing.T, status string, edit func(*run.Package)) env {
	t.Helper()
	outputs := make([]string, 100)
	for i := range outputs {
		outputs[i] = `{"verdict":"ok"}`
	}
	e := setup(t, advise, outputs...)
	scn := run.Scenario{Name: "assign", Level: 1, ModelClass: "c", Autonomy: "advise", Triggers: []run.Trigger{{Type: "event", Source: "tickets"}},
		InputSchema:  json.RawMessage(`{"type":"object","required":["key","status"],"properties":{"status":{"type":"string","maxLength":10}}}`),
		OutputSchema: json.RawMessage(`{"type":"object","required":["verdict"]}`)}
	p := run.Package{Scenarios: map[string]run.Scenario{"assign": scn}, Connections: map[string]run.Connection{
		"desk": {Name: "desk", Scenarios: []string{"assign"}, Status: status, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw", Event: ticketMap(t)}}}}}
	if edit != nil {
		edit(&p)
	}
	raw, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "2.0.0", "sha2", raw); err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte("master"))
	values, err := secret.NewValues(e.pool, key[:], nil)
	if err != nil {
		t.Fatal(err)
	}
	e.s.Values, e.s.PublicURL = values, "https://charter.example.com/"
	return e
}

// issue gives the webhook a key and returns its path and the key.
func issue(t *testing.T, e env, mode string) (path, key string) {
	t.Helper()
	code, out := call(t, e, "PUT", hookBase+"/key", "cli-token", map[string]any{"mode": mode, "replaces": setAt(t, e)})
	if code != http.StatusOK {
		t.Fatalf("issue: %d %v", code, out)
	}
	path = strings.TrimPrefix(out["url"].(string), "https://charter.example.com")
	if path == out["url"] {
		t.Fatalf("url: %v", out["url"])
	}
	key, _ = out["key"].(string)
	return path, key
}

func hookInfo(t *testing.T, e env) map[string]any {
	t.Helper()
	code, out := call(t, e, "GET", "/v1/agents/alert-triage/webhooks", "cli-token", nil)
	if code != http.StatusOK || len(out["items"].([]any)) != 1 {
		t.Fatalf("webhooks: %d %v", code, out)
	}
	return out["items"].([]any)[0].(map[string]any)
}

func setAt(t *testing.T, e env) any {
	t.Helper()
	if k, ok := hookInfo(t, e)["key"].(map[string]any); ok {
		return k["set_at"]
	}
	return nil
}

func send(t *testing.T, e env, path, body string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func ticket(key, status string) string {
	return fmt.Sprintf(`{"kind":"status","ticket":{"key":%q,"status":%q}}`, key, status)
}

func events(t *testing.T, e env) []map[string]any {
	t.Helper()
	code, out := call(t, e, "GET", hookBase+"/events?limit=100", "cli-token", nil)
	if code != http.StatusOK {
		t.Fatalf("events: %d %v", code, out)
	}
	var list []map[string]any
	for _, x := range out["items"].([]any) {
		list = append(list, x.(map[string]any))
	}
	return list
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timeout: " + what)
}

func countOf(t *testing.T, e env, q string, args ...any) (n int) {
	t.Helper()
	if err := e.pool.QueryRow(tenant.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func doneRuns(t *testing.T, e env, status string) int {
	return countOf(t, e, `SELECT count(*) FROM runs WHERE scenario = 'assign' AND state = 'done' AND status = $1`, status)
}

func outcomeOf(t *testing.T, body string) string {
	t.Helper()
	var r run.EventResult
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return strings.TrimSuffix(r.Outcome+":"+r.Reason, ":")
}

// The way of an owner: a key, an event, a run, the state of the webhook at every step.
func TestWebhookWay(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	if w := hookInfo(t, e); w["state"] != "no_key" || w["id"] != nil || w["event"] == nil {
		t.Fatalf("before a key: %v", w)
	}
	path, key := issue(t, e, "header")
	if w := hookInfo(t, e); w["state"] != "waiting" || !strings.HasSuffix(w["url"].(string), path) {
		t.Fatalf("with a key: %v", w)
	}
	code, body := send(t, e, path, ticket("DEMO-1", "Open"), "Authorization", "Bearer "+key, "User-Agent", "Tracker/1")
	if code != http.StatusOK || outcomeOf(t, body) != "accepted" || strings.Contains(body, "run") {
		t.Fatalf("event: %d %s", code, body)
	}
	eventually(t, "the run", func() bool { return doneRuns(t, e, "ok") == 1 })
	w := hookInfo(t, e)
	last := w["last_event"].(map[string]any)
	if w["state"] != "ok" || last["sender"] != "Tracker/1" || last["object_key"] != "DEMO-1" || len(last["runs"].([]any)) != 1 {
		t.Fatalf("after an event: %v", w)
	}

	for _, tc := range []struct{ body, want, state string }{
		{`{"kind":"comment"}`, "filtered", "ok"},
		{`{"kind":"status","ticket":{"key":"DEMO-1"}}`, "rejected:missing_field", "rejected"},
		{`nope`, "rejected:not_json", "rejected"},
		{ticket("DEMO-1", "a status that is too long"), "rejected:input_schema", "rejected"},
		{ticket("DEMO-1", "Done"), "accepted", "ok"},
	} {
		code, body := send(t, e, path, tc.body, "X-Any", key)
		if code != http.StatusOK || outcomeOf(t, body) != tc.want {
			t.Errorf("%s: %d %s, want %s", tc.body, code, body, tc.want)
		}
		if s := hookInfo(t, e)["state"]; s != tc.state {
			t.Errorf("%s: state %v, want %s", tc.body, s, tc.state)
		}
	}
	if d := events(t, e)[3]["detail"].(string); !strings.Contains(d, "status") {
		t.Errorf("detail of a missing field: %q", d)
	}
}

// Until the key is proven every answer is the same, whatever is there.
func TestWebhookRefusals(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	path, key := issue(t, e, "header")
	big := `{"x":"` + strings.Repeat("a", run.WebhookBodyMax) + `"}`
	const want = `{"code":"not_found","error":"not found"}` + "\n"
	check := func(name, path, body string, headers ...string) {
		t.Helper()
		if code, got := send(t, e, path, body, headers...); code != http.StatusNotFound || got != want {
			t.Errorf("%s: %d %s", name, code, got)
		}
	}
	check("no key", path, `{}`)
	check("another key", path, `{}`, "Authorization", "Bearer whk_x")
	check("no webhook", "/v1/webhooks/"+uuid.NewString(), `{}`, "Authorization", "Bearer "+key)
	check("not an id", "/v1/webhooks/x", `{}`, "Authorization", "Bearer "+key)
	check("the key in the path", path+"/"+key, `{}`)
	check("a large body without a key", path, big)
	check("a token of the core", path, `{}`, "Authorization", "Bearer cli-token")
	if w := hookInfo(t, e); w["last_refused_at"] == nil || w["state"] != "waiting" {
		t.Errorf("the owner does not see the refusal: %v", w)
	}
	if code, _ := send(t, e, path, big, "X-Key", key); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a large body with the key: %d", code)
	}

	// another key: the old one dies at once; somebody who saw the old one is told
	was := setAt(t, e)
	path2, key2 := issue(t, e, "header")
	if path2 != path || key2 == key {
		t.Errorf("the address changed or the key did not: %s %s", path, path2)
	}
	check("the old key", path, `{}`, "X-Key", key)
	if code, out := call(t, e, "PUT", hookBase+"/key", "cli-token", map[string]any{"mode": "header", "replaces": was}); code != http.StatusConflict || out["code"] != "stale" {
		t.Errorf("a stale change: %d %v", code, out)
	}
	secretPath, _ := issue(t, e, "url")
	if !strings.HasPrefix(secretPath, path+"/whk_") {
		t.Fatalf("a secret address: %s", secretPath)
	}
	if w := hookInfo(t, e); w["url"] != nil {
		t.Errorf("a secret address is shown again: %v", w["url"])
	}
	if code, body := send(t, e, secretPath, ticket("DEMO-1", "Open")); code != http.StatusOK || outcomeOf(t, body) != "accepted" {
		t.Errorf("by the secret address: %d %s", code, body)
	}
	check("without the secret of the address", path, `{}`, "X-Key", key2)
	if code, _ := call(t, e, "DELETE", hookBase+"/key", "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("revoke: %d", code)
	}
	check("a revoked address", secretPath, `{}`)
	if s := hookInfo(t, e)["state"]; s != "no_key" {
		t.Errorf("state after revoke: %v", s)
	}
	if code, out := call(t, e, "PUT", "/v1/agents/alert-triage/webhooks/desk/other/key", "cli-token", map[string]any{"mode": "header"}); code != http.StatusNotFound || out["code"] != "source_unknown" {
		t.Errorf("a source the agent has not: %d %v", code, out)
	}
	for action, n := range map[string]int{"webhook.key.set": 3, "webhook.key.revoke": 1} {
		if got := countOf(t, e, `SELECT count(*) FROM audit_log WHERE action = $1 AND target = 'webhook:alert-triage/desk/tickets'`, action); got != n {
			t.Errorf("%s: %d rows of the audit log, want %d", action, got, n)
		}
	}
}

func TestWebhookSignature(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	path, key := issue(t, e, "signature")
	sign := func(secret []byte, parts ...string) []byte {
		m := hmac.New(sha256.New, secret)
		for _, p := range parts {
			m.Write([]byte(p))
		}
		return m.Sum(nil)
	}
	body := ticket("DEMO-1", "Open")
	hub := func(secret, body string) string { return "sha256=" + hex.EncodeToString(sign([]byte(secret), body)) }
	if code, out := send(t, e, path, body, "X-Hub-Signature", hub(key, body)); code != http.StatusOK || outcomeOf(t, out) != "accepted" {
		t.Errorf("hub: %d %s", code, out)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, "whsec_"))
	ts := fmt.Sprint(time.Now().Unix())
	std := "v1," + base64.StdEncoding.EncodeToString(sign(raw, "m1.", ts, ".", body))
	if code, out := send(t, e, path, body, "webhook-id", "m1", "webhook-timestamp", ts, "webhook-signature", std); code != http.StatusOK {
		t.Errorf("standard: %d %s", code, out)
	}
	big := `{"x":"` + strings.Repeat("a", run.WebhookBodyMax) + `"}`
	for name, tc := range map[string][]string{
		"unsigned": {body}, "another body": {body, "X-Hub-Signature", hub(key, "{}")}, "the key itself": {body, "Authorization", "Bearer " + key},
		"too large, signed": {big, "X-Hub-Signature", hub(key, big)},
	} {
		if code, _ := send(t, e, path, tc[0], tc[1:]...); code != http.StatusNotFound {
			t.Errorf("%s: %d", name, code)
		}
	}
	// a new master key: the secret moves with the others
	old, next := sha256.Sum256([]byte("master")), sha256.Sum256([]byte("another"))
	values, err := secret.NewValues(e.pool, next[:], old[:])
	if err != nil {
		t.Fatal(err)
	}
	if n, left, err := values.Rekey(tenant.Background()); err != nil || n != 1 || left != 0 {
		t.Fatalf("rekey: %d %d %v", n, left, err)
	}
	if e.s.Values, err = secret.NewValues(e.pool, next[:], nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := send(t, e, path, body, "X-Hub-Signature", hub(key, body)); code != http.StatusOK {
		t.Errorf("after a rekey: %d", code)
	}
	// a secret the system made
	code, out := call(t, e, "PUT", hookBase+"/key", "cli-token", map[string]any{"mode": "signature", "secret": "made-by-the-system", "replaces": setAt(t, e)})
	if code != http.StatusOK || out["key"] != nil {
		t.Fatalf("own secret: %d %v", code, out)
	}
	if code, _ := send(t, e, path, body, "X-Hub-Signature", hub("made-by-the-system", body)); code != http.StatusOK {
		t.Errorf("own secret: %d", code)
	}
	e.s.Values = nil
	if code, out := call(t, e, "PUT", hookBase+"/key", "cli-token", map[string]any{"mode": "signature", "replaces": setAt(t, e)}); code != http.StatusUnprocessableEntity || out["code"] != "no_secrets_key" {
		t.Errorf("without a master key: %d %v", code, out)
	}
}

// SC-005: an object that comes back to a status it had is a new event; a delivery repeated is not,
// also when the repeats come at once.
func TestWebhookRepeats(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	path, key := issue(t, e, "header")
	for i := range 20 {
		if code, body := send(t, e, path, ticket("DEMO-1", []string{"Open", "Review"}[i%2]), "X-Key", key); code != http.StatusOK || outcomeOf(t, body) != "accepted" {
			t.Fatalf("change %d: %d %s", i, code, body)
		}
	}
	eventually(t, "20 runs of 20 changes", func() bool { return doneRuns(t, e, "ok") == 20 })

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { send(t, e, path, ticket("DEMO-2", "Open"), "X-Key", key, "X-Delivery", "d-1") })
	}
	wg.Wait()
	eventually(t, "the run of the repeated delivery", func() bool { return doneRuns(t, e, "ok") == 21 })
	time.Sleep(300 * time.Millisecond)
	if n := countOf(t, e, `SELECT count(*) FROM runs WHERE object_key = 'DEMO-2'`); n != 1 {
		t.Errorf("%d runs of one delivery", n)
	}
	if n := countOf(t, e, `SELECT count(*) FROM webhook_events WHERE outcome = 'duplicate'`); n != 19 {
		t.Errorf("%d duplicates, want 19", n)
	}
	if n := doneRuns(t, e, "skipped"); n != 0 {
		t.Errorf("%d runs skipped as repeats", n)
	}
}

// Two scenarios of one source, one delivery name in two connections: each gets its run.
func TestWebhookFansOut(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, func(p *run.Package) {
		second := p.Scenarios["assign"]
		second.Name = "label"
		p.Scenarios["label"] = second
		desk := p.Connections["desk"]
		desk.Scenarios = []string{"assign", "label"}
		p.Connections["desk"] = desk
	})
	path, key := issue(t, e, "header")
	for range 2 {
		send(t, e, path, ticket("DEMO-1", "Open"), "X-Key", key, "X-Delivery", "d-1")
	}
	eventually(t, "two runs", func() bool {
		return countOf(t, e, `SELECT count(*) FROM runs WHERE state = 'done' AND status = 'ok'`) == 2
	})
	if ev := events(t, e); len(ev[1]["runs"].([]any)) != 2 {
		t.Errorf("runs of the event: %v", ev)
	}
}

func TestWebhookHeld(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	path, key := issue(t, e, "header")
	take := func(object string) string {
		t.Helper()
		code, body := send(t, e, path, ticket(object, "Open"), "X-Key", key)
		if code != http.StatusOK {
			t.Fatalf("%d %s", code, body)
		}
		return outcomeOf(t, body)
	}
	for action, want := range map[string]string{"pause": "held:paused", "stop": "held:stopped"} {
		if code, out := call(t, e, "POST", "/v1/agents/alert-triage/"+action, "cli-token", map[string]any{"reason": "test"}); code != http.StatusOK {
			t.Fatalf("%s: %d %v", action, code, out)
		}
		if got := take("DEMO-1"); got != want {
			t.Errorf("%s: %s", action, got)
		}
		if code, out := call(t, e, "POST", "/v1/agents/alert-triage/resume", "cli-token", map[string]any{"reason": "test"}); code != http.StatusOK {
			t.Fatalf("resume: %d %v", code, out)
		}
	}
	if s := hookInfo(t, e)["state"]; s != "held" {
		t.Errorf("state: %v", s)
	}
	if n := countOf(t, e, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs of held events", n)
	}

	// a person runs a held event; asked twice, it runs once
	id := events(t, e)[0]["id"].(string)
	for range 2 {
		if code, out := call(t, e, "POST", hookBase+"/events/"+id+"/replay", "cli-token", map[string]any{"request_id": "r1"}); code != http.StatusOK || out["outcome"] != "accepted" {
			t.Fatalf("replay: %d %v", code, out)
		}
	}
	eventually(t, "the replayed run", func() bool { return doneRuns(t, e, "ok") == 1 })
	if ev := events(t, e); len(ev) != 3 || ev[0]["replay_of"] != id {
		t.Errorf("events after a replay: %v", ev)
	}
	if n := countOf(t, e, `SELECT count(*) FROM audit_log WHERE action = 'webhook.replay'`); n != 1 {
		t.Errorf("webhook.replay: %d rows", n)
	}

	// a loop: the agent acts on the object, the system sends the next event at once
	acted := func(ago string) {
		if _, err := e.pool.Exec(tenant.Background(), `INSERT INTO agent_acts (agent, object_key, at) VALUES ('alert-triage', 'DEMO-9', now() - $1::interval)
			ON CONFLICT (org_id, agent, object_key) DO UPDATE SET at = excluded.at`, ago); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 10; i++ {
		acted("1 second")
		if got, want := take("DEMO-9"), map[bool]string{true: "accepted", false: "held:loop"}[i < 10]; got != want {
			t.Fatalf("event %d of a loop: %s, want %s", i, got, want)
		}
	}
	if got := take("DEMO-8"); got != "accepted" {
		t.Errorf("another object during a loop: %s", got)
	}
	acted("3 minutes")
	if got := take("DEMO-9"); got != "accepted" {
		t.Errorf("after two quiet minutes: %s", got)
	}

	// the minute of the webhook
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE webhooks SET window_at = now(), window_started = 60`); err != nil {
		t.Fatal(err)
	}
	if got := take("DEMO-7"); got != "held:limit" {
		t.Errorf("over the runs of a minute: %s", got)
	}
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE webhooks SET window_at = now(), window_received = 600`); err != nil {
		t.Fatal(err)
	}
	if code, body := send(t, e, path, ticket("DEMO-7", "Open"), "X-Key", key); code != http.StatusTooManyRequests {
		t.Errorf("over the events of a minute: %d %s", code, body)
	}
	if hookInfo(t, e)["dropped_at"] == nil {
		t.Error("the owner does not see that events were dropped")
	}
}

// The key is nowhere but in the answer that gave it: the sender repeats it in the body and in the header
// the map takes the delivery from.
func TestWebhookKeyLeaks(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, func(p *run.Package) {
		desk := p.Connections["desk"]
		tr := desk.Triggers["tickets"]
		tr.Event.Input["note"] = eventmap.Field{Path: "$.note"}
		desk.Triggers["tickets"] = tr
	})
	path, key := issue(t, e, "header")
	b64 := base64.StdEncoding.EncodeToString([]byte("u:" + key))
	body := fmt.Sprintf(`{"kind":"status","note":"token %s","ticket":{"key":"DEMO-1","status":"Open"}}`, key)
	for _, h := range [][]string{{"X-Delivery", key}, {"Authorization", "Basic " + b64}} {
		if code, out := send(t, e, path, body, h...); code != http.StatusOK || outcomeOf(t, out) != "accepted" {
			t.Fatalf("%d %s", code, out)
		}
	}
	eventually(t, "the runs", func() bool { return doneRuns(t, e, "ok") == 2 })
	rows, err := e.pool.Query(tenant.Infra(tenant.Background()), `SELECT relname FROM pg_class WHERE relnamespace = current_schema()::regnamespace AND relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	sys := tenant.System(tenant.Background(), tenant.Installation)
	for _, tbl := range tables {
		for _, mark := range []string{key, b64} {
			var n int
			if err := e.pool.QueryRow(sys, `SELECT count(*) FROM `+tbl+` x WHERE x::text LIKE '%' || $1 || '%' OR x::text LIKE '%' || $2 || '%'`,
				mark, hex.EncodeToString([]byte(mark))).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				t.Errorf("the key is in %d rows of %s", n, tbl)
			}
		}
	}

	// what was sent: opened by a person, written to the audit log, deleted by hand
	id := events(t, e)[0]["id"].(string)
	code, out := call(t, e, "GET", hookBase+"/events/"+id, "cli-token", nil)
	if code != http.StatusOK || !strings.Contains(out["body"].(string), "DEMO-1") {
		t.Fatalf("body: %d %v", code, out)
	}
	if code, _ := call(t, e, "DELETE", hookBase+"/events", "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("clear: %d", code)
	}
	if ev := events(t, e); len(ev) != 2 || ev[0]["has_body"] != false {
		t.Errorf("after a clear: %v", ev)
	}
	if code, out := call(t, e, "POST", hookBase+"/events/"+id+"/replay", "cli-token", map[string]any{"request_id": "r"}); code != http.StatusGone || out["code"] != "body_gone" {
		t.Errorf("replay without a body: %d %v", code, out)
	}
	for _, action := range []string{"webhook.body", "webhook.clear"} {
		if n := countOf(t, e, `SELECT count(*) FROM audit_log WHERE action = $1`, action); n != 1 {
			t.Errorf("%s: %d rows", action, n)
		}
	}
}

// A live agent without a place to answer in writes nowhere for an event of a webhook, and still
// answers in the default channel for an event of a system of the platform.
func TestWebhookQuiet(t *testing.T) {
	e := setupWebhook(t, run.ConnActive, nil)
	path, key := issue(t, e, "header")
	send(t, e, path, ticket("DEMO-1", "Open"), "X-Key", key)
	eventually(t, "the run", func() bool { return doneRuns(t, e, "ok") == 1 })
	if n := e.ch.PostCount(); n != 0 {
		t.Errorf("%d messages of a run with no place to answer", n)
	}
	if n := countOf(t, e, `SELECT count(*) FROM runs WHERE (envelope->>'shadow')::boolean IS TRUE`); n != 0 {
		t.Fatal("the run is in shadow: the test shows nothing")
	}
}

var _ = bytes.NewReader

// The owner is told when the next event will be read another way than the last one, and when the former
// owner of the agent knows the key; a new key ends both.
func TestWebhookWarnings(t *testing.T) {
	e := setupWebhook(t, run.ConnShadow, nil)
	warnings := func() string { return fmt.Sprint(hookInfo(t, e)["warnings"]) }
	path, key := issue(t, e, "header")
	if code, out := send(t, e, path, ticket("DEMO-1", "Open"), "X-Key", key); code != http.StatusOK {
		t.Fatalf("%d %s", code, out)
	}
	eventually(t, "the run", func() bool { return len(events(t, e)[0]["runs"].([]any)) == 1 })
	if w := warnings(); w != "[]" {
		t.Fatalf("nothing changed: %s", w)
	}
	republish := func(version string, edit func(*run.Package)) {
		t.Helper()
		cur, err := run.CurrentOf(tenant.Background(), e.pool, "alert-triage")
		if err != nil {
			t.Fatal(err)
		}
		p := cur.Package
		p.Connections = map[string]run.Connection{"desk": p.Connections["desk"]}
		edit(&p)
		raw, _ := json.Marshal(p)
		if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "alert-triage", Team: "sre"}, version, "sha", raw); err != nil {
			t.Fatal(err)
		}
	}
	republish("2.1.0", func(p *run.Package) {
		c := p.Connections["desk"]
		c.Channels = map[string]string{"shadow": "x"}
		p.Connections["desk"] = c
	})
	if w := warnings(); w != "[]" {
		t.Fatalf("a version that reads events the same way: %s", w)
	}
	republish("2.2.0", func(p *run.Package) {
		s := ticketMap(t)
		s.DeliveryID = nil
		c := p.Connections["desk"]
		c.Triggers = map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw", Event: s}}
		p.Connections["desk"] = c
	})
	if w := warnings(); w != "[no_delivery_id input_changed]" {
		t.Fatalf("a version that reads events another way: %s", w)
	}
	bob := testdb.Account(t, e.pool, "https://idp.example.com", "bob-sub", "bob")
	if err := (&registry.Store{Pool: e.pool}).Transfer(tenant.Background(), "alert-triage", bob, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if w := warnings(); w != "[no_delivery_id transferred input_changed]" {
		t.Fatalf("after the transfer: %s", w)
	}
	if code, _ := send(t, e, path, ticket("DEMO-2", "Open"), "X-Key", key); code != http.StatusOK {
		t.Fatalf("the webhook stopped with the transfer: %d", code)
	}
	issue(t, e, "header")
	if w := warnings(); w != "[no_delivery_id]" {
		t.Fatalf("after a new key: %s", w)
	}
}
