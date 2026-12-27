package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// mailer is an agent of alice that writes letters and sends one a person approves; bob may talk to it.
func mailer(t *testing.T, e env) {
	t.Helper()
	scn := run.Scenario{Name: "mail", Level: 2, ModelClass: "c", Autonomy: "act", Memory: "thread", Template: `{{.output.reply}}`,
		OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Action: "mail.send", ActionInput: "letter",
		Approval: &run.Approval{}, Triggers: []run.Trigger{{Type: "message", Source: "people"}}}
	conn := func(ct run.ConnectionTrigger) run.Connection {
		return run.Connection{Name: "team", Status: run.ConnActive, Scenarios: []string{"mail"}, Channels: map[string]string{"reply": "town-square"},
			Triggers: map[string]run.ConnectionTrigger{"people": ct}}
	}
	for name, ct := range map[string]run.ConnectionTrigger{"mailer": {Receiver: run.ReceiverWeb, Users: []string{"bob"}}, "channel-only": {}} {
		pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"mail": scn}, Connections: map[string]run.Connection{"team": conn(ct)}})
		var alice uuid.UUID
		if err := e.pool.QueryRow(tenant.Background(), `SELECT id FROM accounts WHERE username = 'alice'`).Scan(&alice); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: name, Team: "t", OwnerID: alice}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
		testdb.OpenAgent(t, e.pool, name)
		if code, out := call(t, e, "PUT", "/v1/agents/"+name+"/connections/team/live", "platform-token", map[string]any{"version": "1.0.0", "mode": "live"}); code != http.StatusOK {
			t.Fatalf("grant %s: %d %v", name, code, out)
		}
	}
}

func startTalk(t *testing.T, e env, agent, who, messageID, text string) (string, string) {
	t.Helper()
	code, out := call(t, e, "POST", "/v1/agents/"+agent+"/conversations", who, map[string]any{"message_id": messageID, "text": text})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("start a talk with %s as %s: %d %v", agent, who, code, out)
	}
	return out["conversation"].(map[string]any)["id"].(string), out["run_id"].(string)
}

// Story 3 of spec 025: a letter from the question to the sending, inside the UI. Nothing goes to the
// channel of the connection; the person of the talk approves; what was said is closed to the owner of the
// agent, and an administrator who reads it is written down.
func TestTalk(t *testing.T) {
	const letter = `{"reply":"Here is the letter","letter":{"to":"ann@example.com","body":"the secret plan"}}`
	e, s := setupObjects(t, `{"reply":"Whom to?","letter":null}`, letter)
	s.Journal = journal.New(e.pool, journal.Options{})
	mailer(t, e)

	id, first := startTalk(t, e, "mailer", "bob-token", "m1", "write a letter\nabout the plan")
	if again, r := startTalk(t, e, "mailer", "bob-token", "m1", "write a letter\nabout the plan"); again != id || r != first {
		t.Fatalf("a repeated first message: talk %s run %s, want %s %s", again, r, id, first)
	}
	if st := waitStatus(t, e, first); st != run.StatusOK {
		t.Fatalf("the first answer: %s", st)
	}
	base := "/v1/conversations/" + id
	code, sent := call(t, e, "POST", base+"/messages", "bob-token", map[string]any{"message_id": "m2", "text": "to Ann"})
	if code != http.StatusAccepted {
		t.Fatalf("the second message: %d %v", code, sent)
	}
	second := sent["run_id"].(string)
	var wait map[string]any
	waitUntil(t, "the wait", func() bool {
		_, talk := call(t, e, "GET", base, "bob-token", nil)
		if ws, _ := talk["waits"].([]any); len(ws) == 1 {
			wait = ws[0].(map[string]any)
			return true
		}
		return false
	})
	if b, _ := json.Marshal(wait["action"]); !strings.Contains(string(b), "the secret plan") || wait["tool"] != "mail.send" {
		t.Fatalf("the wait shows %v", wait)
	}
	waitPath := "/v1/waits/" + wait["id"].(string)
	for who, want := range map[string]int{"bob-token": http.StatusOK, "alice-token": http.StatusOK, "platform-token": http.StatusOK} {
		if code, w := call(t, e, "GET", waitPath, who, nil); code != want || w["fingerprint"] != wait["fingerprint"] {
			t.Fatalf("the wait as %s: %d %v", who, code, w)
		}
	}
	if _, l := call(t, e, "GET", "/v1/waits", "bob-token", nil); l["waits"].([]any)[0].(map[string]any)["conversation"] != id {
		t.Fatalf("the list of waits of bob: %v", l)
	}
	if code, out := call(t, e, "POST", waitPath+"/resolve", "bob-token", map[string]any{"decision": "approve", "fingerprint": wait["fingerprint"]}); code != http.StatusOK {
		t.Fatalf("bob approves: %d %v", code, out)
	}
	if st := waitStatus(t, e, second); st != run.StatusOK {
		t.Fatalf("the run of the letter: %s", st)
	}
	_, page := call(t, e, "GET", base+"/messages", "bob-token", nil)
	var texts []string
	for _, m := range page["messages"].([]any) {
		texts = append(texts, m.(map[string]any)["text"].(string))
	}
	if got := strings.Join(texts, "|"); !strings.HasPrefix(got, "write a letter\nabout the plan|Whom to?|to Ann|Here is the letter|") || !strings.Contains(got, "done (`mail.send`)") {
		t.Fatalf("messages: %s", got)
	}
	if b, _ := json.Marshal(page); !strings.Contains(string(b), `"tool":"mail.send"`) {
		t.Fatalf("the answer after the action does not tell of it: %s", b)
	}
	if n := e.ch.PostCalls() + len(e.ch.ApprovalRequests()); n != 0 {
		t.Fatalf("%d messages went to the channel of the team", n)
	}

	// the events of the talk, numbered from one
	evs := stream(t, e, base+"/events?after=0", "bob-token", nil)
	seen := map[string]int{}
	for seen["wait.closed"] == 0 {
		ev, ok := <-evs
		if !ok {
			t.Fatalf("the stream ended: %v", seen)
		}
		seen[ev.event]++
	}
	if seen["message"] == 0 || seen["run"] == 0 || seen["wait.opened"] != 1 {
		t.Fatalf("events: %v", seen)
	}

	// who sees what
	if code, out := call(t, e, "GET", base, "alice-token", nil); code != http.StatusNotFound {
		t.Fatalf("the owner of the agent opens the talk: %d %v", code, out)
	}
	for _, p := range []string{"/v1/runs/" + second, "/v1/journal/runs/" + second, "/v1/runs"} {
		_, out := call(t, e, "GET", p, "alice-token", nil)
		b, _ := json.Marshal(out)
		if s := string(b); !strings.Contains(s, second) || strings.Contains(s, "secret plan") || strings.Contains(s, "to Ann") {
			t.Fatalf("%s as the owner of the agent: %s", p, s)
		}
	}
	var seq int64
	if err := e.pool.QueryRow(tenant.Background(), `SELECT min(seq) FROM run_steps WHERE run_id = $1 AND kind = 'model_call'`, second).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"body", "context"} {
		p := "/v1/journal/runs/" + second + "/steps/" + jsonOf(seq) + "/" + what
		if code, out := call(t, e, "GET", p, "alice-token", nil); code != http.StatusForbidden || out["code"] != "content_closed" {
			t.Fatalf("%s as the owner of the agent: %d %v", what, code, out)
		}
		if code, out := call(t, e, "GET", p, "platform-token", nil); code != http.StatusOK {
			t.Fatalf("%s as an administrator: %d %v", what, code, out)
		}
	}
	if code, _ := call(t, e, "GET", base+"/messages", "platform-token", nil); code != http.StatusOK {
		t.Fatalf("an administrator reads: %d", code)
	}
	if code, _ := call(t, e, "POST", base+"/messages", "platform-token", map[string]any{"message_id": "x", "text": "x"}); code != http.StatusNotFound {
		t.Fatalf("an administrator writes in the talk of bob: %d", code)
	}
	var read int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'conversation.read' AND target = ANY($1)`,
		[]string{id, wait["id"].(string)}).Scan(&read); err != nil || read != 3 { // the messages, the wait as alice and as the platform
		t.Fatalf("%d reads in the audit log, %v", read, err)
	}

	// a channel driver that knows the id gets nothing of the talk
	if code, out := call(t, e, "POST", "/v1/conversations/mailer/team/people", "platform-token",
		map[string]any{"conversation": id, "message_id": "z", "author": "bob", "text": "what did we say?"}); code != http.StatusNotFound {
		t.Fatalf("a message of a channel in the talk: %d %v", code, out)
	}

	// rename, rate, archive
	if code, out := call(t, e, "PATCH", base, "bob-token", map[string]any{"title": "Ann"}); code != http.StatusOK || out["title"] != "Ann" {
		t.Fatalf("rename: %d %v", code, out)
	}
	answer := page["messages"].([]any)[1].(map[string]any)["seq"].(float64)
	if code, out := call(t, e, "PUT", base+"/messages/"+jsonOf(answer)+"/rating", "bob-token", map[string]any{"value": "up"}); code != http.StatusOK || out["rating"] != "up" {
		t.Fatalf("rate: %d %v", code, out)
	}
	if l := readChat(t, e, "bob-token", ""); len(l.talks) != 1 || l.talks[0]["agent"] != "mailer" || l.talks[0]["title"] != "Ann" {
		t.Fatalf("the talks of bob: %+v", l)
	}
	if l := readChat(t, e, "alice-token", ""); len(l.talks) != 0 {
		t.Fatalf("alice sees the talk of bob in her list: %+v", l)
	}
	if code, _ := call(t, e, "PATCH", base, "bob-token", map[string]any{"archived": true}); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	if code, out := call(t, e, "POST", base+"/messages", "bob-token", map[string]any{"message_id": "m9", "text": "?"}); code != http.StatusConflict || out["code"] != "archived" {
		t.Fatalf("a message in an archived talk: %d %v", code, out)
	}
}

// Who may talk and how: a person the web source lets in as the connection is granted, the owner always, in
// shadow where it does not let him in; nobody to a paused agent.
func TestTalkPlaces(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"Sent","letter":{"to":"ann@example.com"}}`)
	mailer(t, e)
	place := func(who, agent string) map[string]any {
		t.Helper()
		_, out := call(t, e, "GET", "/v1/chat", who, nil)
		for _, a := range out["agents"].([]any) {
			if m := a.(map[string]any); m["name"] == agent {
				return m
			}
		}
		return nil
	}
	check := func(who, agent string, own bool, want map[string]any) {
		t.Helper()
		a := place(who, agent)
		if a == nil || a["own"] != own || jsonOf(a["talk"]) != jsonOf(want) {
			t.Errorf("%s as %s: %v, want own %v %v", agent, who, a, own, want)
		}
	}
	check("bob-token", "mailer", false, map[string]any{"connection": "team", "mode": "active"})
	check("alice-token", "mailer", true, map[string]any{"connection": "team", "mode": "active"}) // its owner, whomever it names
	check("alice-token", "channel-only", true, map[string]any{"connection": "team", "mode": "shadow", "why": "no_web"})
	if a := place("bob-token", "channel-only"); a != nil {
		t.Errorf("bob sees an agent of a channel: %v", a)
	}
	if code, _ := call(t, e, "POST", "/v1/agents/channel-only/conversations", "bob-token", map[string]any{"message_id": "a", "text": "hi"}); code != http.StatusNotFound {
		t.Errorf("bob talks to it: %d", code)
	}

	// the owner in shadow: the draft is said, nobody is asked and nothing is sent
	id, r := startTalk(t, e, "channel-only", "alice-token", "m1", "write to Ann")
	if st := waitStatus(t, e, r); st != run.StatusOK {
		t.Fatalf("in shadow: %s", st)
	}
	var drafts int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM drafts WHERE run_id = $1`, r).Scan(&drafts); err != nil || drafts != 0 {
		t.Fatalf("%d drafts of an action in shadow, %v", drafts, err)
	}
	if n := e.ch.PostCalls(); n != 0 {
		t.Fatalf("%d messages went to the channel", n)
	}

	for _, agent := range []string{"mailer", "channel-only"} {
		if code, out := call(t, e, "POST", "/v1/agents/"+agent+"/pause", "alice-token", map[string]any{"reason": "test"}); code != http.StatusOK {
			t.Fatalf("pause %s: %d %v", agent, code, out)
		}
	}
	check("bob-token", "mailer", false, map[string]any{"connection": "team", "mode": "active", "closed": "paused"})
	if code, out := call(t, e, "POST", "/v1/conversations/"+id+"/messages", "alice-token", map[string]any{"message_id": "m2", "text": "and?"}); code != http.StatusConflict || out["code"] != "agent_held" {
		t.Fatalf("a message to a paused agent: %d %v", code, out)
	}
	// an agent that works on objects is talked to on their screen
	if code, out := call(t, e, "POST", "/v1/agents/builder/conversations", "platform-token", map[string]any{"message_id": "a", "text": "hi"}); code != http.StatusConflict || out["code"] != "no_talk" || out["reason"] != "object" {
		t.Fatalf("a talk with the builder: %d %v", code, out)
	}
}

// The same names in another organization see nothing of a talk.
func TestTalkOfAnotherOrganization(t *testing.T) { talkOfAnotherOrganization(t) }

func TestTalkOfAnotherOrganizationAsOwner(t *testing.T) {
	testdb.AsOwner(t)
	talkOfAnotherOrganization(t)
}

func talkOfAnotherOrganization(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"Hello","letter":null}`)
	mailer(t, e)
	id, r := startTalk(t, e, "mailer", "bob-token", "m1", "hello")
	waitStatus(t, e, r)
	sys := tenant.System(tenant.Background(), tenant.Installation)
	other := uuid.New()
	if _, err := e.pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, 'other', 'other')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(sys, `UPDATE conversations SET org_id = $1 WHERE id = $2`, other, id); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bob-token", "platform-token"} {
		if code, out := call(t, e, "GET", "/v1/conversations/"+id, who, nil); code != http.StatusNotFound {
			t.Errorf("as %s of another organization: %d %v", who, code, out)
		}
	}
	if l := readChat(t, e, "bob-token", ""); len(l.talks) != 0 {
		t.Errorf("the list: %+v", l)
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// How much of a talk the agent remembers: nothing is said of a short one; a full one comes to its people as an event without
// the notes; the notes are for those who may read the talk, and an administrator who reads them is written down.
func TestTalkMemory(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"Here it is","letter":null}`)
	mailer(t, e)
	id, first := startTalk(t, e, "mailer", "bob-token", "m1", "hello")
	waitStatus(t, e, first)
	base := "/v1/conversations/" + id
	code, m := call(t, e, "GET", base+"/memory", "bob-token", nil)
	if code != http.StatusOK || m["conversation"] != id || m["used"].(float64) > 0.1 || m["boundary_seq"] != nil || m["missing"] != false || m["summary"] != nil {
		t.Fatalf("a short talk: %d %v", code, m)
	}
	ctx := tenant.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// 12 000 tokens of the 16 000 an unknown window gives
	exec(`INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, message_id)
		SELECT 'mailer', 'team', $1, CASE WHEN n % 2 = 1 THEN 'user' ELSE 'agent' END, 'bob', repeat('word ', 48), '' FROM generate_series(1, 120) n`, id)
	_, sent := call(t, e, "POST", base+"/messages", "bob-token", map[string]any{"message_id": "m2", "text": "go on"})
	waitStatus(t, e, sent["run_id"].(string))
	var event string
	waitUntil(t, "the event of the memory", func() bool {
		return e.pool.QueryRow(ctx, `SELECT data::text FROM conversation_events WHERE conversation_id = $1 AND type = 'memory'`, id).Scan(&event) == nil
	})
	var ev map[string]any
	if err := json.Unmarshal([]byte(event), &ev); err != nil || ev["conversation"] != id || ev["used"].(float64) < 0.7 || ev["used"].(float64) >= 0.8 {
		t.Fatalf("the event: %s", event)
	}
	exec(`INSERT INTO conversation_memory (agent, connection, conversation, first_seq, through_seq, summary)
		SELECT 'mailer', 'team', $1, min(seq), min(seq) + 60, '{"facts":["the plan is secret"]}' FROM conversation_messages WHERE conversation = $1`, id)
	if _, m = call(t, e, "GET", base+"/memory", "bob-token", nil); m["boundary_seq"] == nil || m["updated_at"] == nil || !strings.Contains(jsonOf(m["summary"]), "the plan is secret") || m["used"].(float64) >= ev["used"].(float64) {
		t.Fatalf("with notes: %v", m)
	}
	// more than the budget before the notes catch up: the boundary moves up to where the history begins
	exec(`INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, message_id)
		SELECT 'mailer', 'team', $1, 'user', 'bob', repeat('word ', 48), '' FROM generate_series(1, 200) n`, id)
	was := m["boundary_seq"].(float64)
	if _, m = call(t, e, "GET", base+"/memory", "bob-token", nil); m["missing"] != true || m["used"].(float64) != 1 || m["boundary_seq"].(float64) <= was {
		t.Fatalf("over the budget: %v", m)
	}
	if code, _ := call(t, e, "GET", base+"/memory", "alice-token", nil); code != http.StatusNotFound {
		t.Fatalf("the owner of the agent reads the notes of the talk of bob: %d", code)
	}
	if code, _ := call(t, e, "GET", base+"/memory", "platform-token", nil); code != http.StatusOK {
		t.Fatalf("an administrator: %d", code)
	}
	var read int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'conversation.read' AND target = $1`, id).Scan(&read); err != nil || read != 1 {
		t.Fatalf("%d reads in the audit log, %v", read, err)
	}
}

// A message over the limit is refused by its size and not as broken JSON.
func TestMessageTooLarge(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"ok","letter":null}`)
	mailer(t, e)
	huge := map[string]any{"message_id": "m1", "text": strings.Repeat("word ", 300_000)}
	for _, path := range []string{"/v1/agents/mailer/conversations", "/v1/conversations/mailer/team/people"} {
		who := "bob-token"
		if strings.HasSuffix(path, "people") {
			who = "platform-token"
		}
		if code, out := call(t, e, "POST", path, who, huge); code != http.StatusRequestEntityTooLarge || out["code"] != "too_large" || out["limit"].(float64) != 1<<20 {
			t.Errorf("%s: %d %v", path, code, out)
		}
	}
}
