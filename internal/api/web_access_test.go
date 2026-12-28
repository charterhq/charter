package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func seeAgent(t *testing.T, e env, who, agent, to string, want int) map[string]any {
	t.Helper()
	code, out := call(t, e, "PATCH", "/v1/agents/"+agent, who, map[string]any{"visible_to": to})
	if code != want {
		t.Fatalf("%s sets %s to %q: %d %v, want %d", who, agent, to, code, out, want)
	}
	return out
}

func accountOf(t *testing.T, e env, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.pool.QueryRow(tenant.Background(), `SELECT id FROM accounts WHERE username = $1`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Spec 036: the owner closes an agent and opens it, a list of the package narrows who comes in, and what a colleague
// began before stays theirs to read and to reject.
func TestCloseAgent(t *testing.T) {
	const letter = `{"reply":"Here is the letter","letter":{"to":"ann@example.com","body":"hello"}}`
	e, _ := setupObjects(t, letter)
	mailer(t, e)
	id, r := startTalk(t, e, "mailer", "bob-token", "m1", "write to Ann")
	var wait map[string]any
	waitUntil(t, "the wait", func() bool {
		_, talk := call(t, e, "GET", "/v1/conversations/"+id, "bob-token", nil)
		if ws, _ := talk["waits"].([]any); len(ws) == 1 {
			wait = ws[0].(map[string]any)
			return true
		}
		return false
	})
	sees := func(who string) bool {
		t.Helper()
		_, out := call(t, e, "GET", "/v1/chat", who, nil)
		for _, a := range out["agents"].([]any) {
			if a.(map[string]any)["name"] == "mailer" {
				return true
			}
		}
		return false
	}

	seeAgent(t, e, "bob-token", "mailer", "owner", http.StatusNotFound)
	seeAgent(t, e, "alice-token", "mailer", "everyone", http.StatusUnprocessableEntity)
	seeAgent(t, e, "alice-token", "mailer", "installation", http.StatusForbidden)
	seeAgent(t, e, "alice-token", "mailer", "owner", http.StatusOK)
	seeAgent(t, e, "alice-token", "mailer", "owner", http.StatusOK) // again: nothing is written

	if sees("bob-token") || !sees("alice-token") {
		t.Fatalf("a closed agent: bob %v, alice %v", sees("bob-token"), sees("alice-token"))
	}
	say := map[string]any{"message_id": "m2", "text": "and to Bob"}
	for _, path := range []string{"/v1/agents/mailer/conversations", "/v1/conversations/" + id + "/messages"} {
		if code, out := call(t, e, "POST", path, "bob-token", say); code != http.StatusNotFound {
			t.Fatalf("%s of a closed agent: %d %v", path, code, out)
		}
	}
	resolve := "/v1/waits/" + wait["id"].(string) + "/resolve"
	if code, out := call(t, e, "POST", resolve, "bob-token", map[string]any{"decision": "approve", "fingerprint": wait["fingerprint"]}); code != http.StatusForbidden || out["code"] != "agent_closed" {
		t.Fatalf("bob approves in a closed agent: %d %v", code, out)
	}
	if code, out := call(t, e, "GET", "/v1/conversations/"+id+"/messages", "bob-token", nil); code != http.StatusOK || len(out["messages"].([]any)) == 0 {
		t.Fatalf("bob reads his talk: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", resolve, "bob-token", map[string]any{"decision": "reject"}); code != http.StatusOK {
		t.Fatalf("bob rejects: %d %v", code, out)
	}
	if st := waitStatus(t, e, r); st != run.StatusCancelled {
		t.Fatalf("the rejected run: %s", st)
	}

	// open again: the list of the package lets bob in and nobody else
	carol := testdb.Session(t, e.pool, testdb.Account(t, e.pool, "https://idp.example", "sub-carol", "carol"))
	e.people["carol-token"] = carol
	seeAgent(t, e, "alice-token", "mailer", "org", http.StatusOK)
	if !sees("bob-token") || sees("carol-token") {
		t.Fatalf("an open agent with a list: bob %v, carol %v", sees("bob-token"), sees("carol-token"))
	}
	_, set := call(t, e, "GET", "/v1/agents/mailer", "alice-token", nil)
	if set["name"] != "mailer" {
		t.Fatalf("the agent: %v", set)
	}
	rows, err := e.pool.Query(tenant.Background(), `SELECT details FROM audit_log WHERE action = 'agent.visible_to' ORDER BY at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var said []string
	for rows.Next() {
		var d map[string]any
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		said = append(said, d["from"].(string)+">"+d["visible_to"].(string))
	}
	if len(said) != 2 || said[0] != "org>owner" || said[1] != "owner>org" {
		t.Fatalf("the audit log: %v", said)
	}
}

// A change that is refused changes nothing: not the visibility either.
func TestSettingsAtOnce(t *testing.T) {
	e, _ := setupObjects(t)
	mailer(t, e)
	if code, out := call(t, e, "PATCH", "/v1/agents/mailer", "alice-token", map[string]any{"visible_to": "owner", "alias": "a\u0007b"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad alias: %d %v", code, out)
	}
	var to string
	if err := e.pool.QueryRow(tenant.Background(), `SELECT visible_to FROM agents WHERE name = 'mailer'`).Scan(&to); err != nil || to != "org" {
		t.Fatalf("after a refused change: %q %v", to, err)
	}
}

// A role on an object lets nobody start an agent that was closed, neither the person nor a token of theirs.
func TestCloseAgentOfObject(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"hi"}`)
	if _, err := e.pool.Exec(tenant.Background(), `INSERT INTO api_token_owners (name, account_id, bound_by) VALUES ('hook', $1, $1)`, accountOf(t, e, "bob")); err != nil {
		t.Fatal(err)
	}
	code, obj := call(t, e, "POST", "/v1/agents/builder/objects", "bob-token", map[string]any{"connection": "platform"})
	if code != http.StatusCreated {
		t.Fatalf("an open agent: %d %v", code, obj)
	}
	id := obj["id"].(string)
	_, opened := call(t, e, "POST", "/v1/objects/"+id+"/conversations", "bob-token", map[string]any{})
	cid := opened["conversation"].(map[string]any)["id"].(string)
	seeAgent(t, e, "platform-token", "builder", "owner", http.StatusOK)

	for _, who := range []string{"bob-token", "hook-token"} {
		if code, out := call(t, e, "POST", "/v1/agents/builder/objects", who, map[string]any{"connection": "platform"}); code != http.StatusNotFound {
			t.Errorf("%s creates an object: %d %v", who, code, out)
		}
		for path, body := range map[string]map[string]any{
			"/transitions":                        {"to": "x", "rev": 1},
			"/runs":                               {"scenario": "intake", "rev": 1},
			"/prepare":                            {"to": "x"},
			"/answers":                            {"to": "x", "rev": 1, "answers": map[string]any{}},
			"/conversations":                      {},
			"/conversations/" + cid + "/messages": {"message_id": "m1", "text": "hi"},
		} {
			if code, out := call(t, e, "POST", "/v1/objects/"+id+path, who, body); code != http.StatusForbidden || out["code"] != "forbidden" {
				t.Errorf("%s posts %s: %d %v", who, path, code, out)
			}
		}
		if code, out := call(t, e, "GET", "/v1/objects/"+id, who, nil); code != http.StatusOK {
			t.Errorf("%s reads the object: %d %v", who, code, out)
		}
	}
	// the administrator goes on
	if code, out := call(t, e, "POST", "/v1/objects/"+id+"/conversations", "platform-token", map[string]any{}); code != http.StatusCreated {
		t.Errorf("the platform: %d %v", code, out)
	}
	seeAgent(t, e, "platform-token", "builder", "org", http.StatusOK)
	if code, out := call(t, e, "POST", "/v1/objects/"+id+"/conversations/"+cid+"/messages", "hook-token", map[string]any{"message_id": "m1", "text": "hi"}); code != http.StatusAccepted {
		b, _ := json.Marshal(out)
		t.Errorf("a token of bob once it is open: %d %s", code, b)
	}
}

// A system that names the owner as the author does not get into a closed agent.
func TestCloseAgentToSystems(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"hi","letter":null}`)
	mailer(t, e)
	say := func(author, message string) (int, map[string]any) {
		return call(t, e, "POST", "/v1/conversations/mailer/team/people", "platform-token",
			map[string]any{"conversation": "c1", "message_id": message, "author": author, "text": "hi"})
	}
	if code, out := say("bob", "m1"); code != http.StatusAccepted && code != http.StatusOK {
		t.Fatalf("an open agent: %d %v", code, out)
	}
	seeAgent(t, e, "alice-token", "mailer", "owner", http.StatusOK)
	for _, author := range []string{"bob", "alice"} {
		if code, out := say(author, "m2"); code != http.StatusForbidden {
			t.Errorf("a closed agent as %s: %d %v", author, code, out)
		}
	}
}

// chatFiles are the files of an agent people talk to through a web source, which names users when there are any.
func chatFiles(t *testing.T, version, users string) []run.PublishFile {
	t.Helper()
	return triageFiles(t, version, func(p, c string) string {
		if strings.HasSuffix(p, "scenario.yml") {
			c = strings.Replace(c, "    - {type: event, source: tickets}\n", "    - {type: event, source: tickets}\n    - {type: message, source: chat}\n", 1)
		}
		if strings.HasSuffix(p, "input.schema.json") {
			c = strings.Replace(c, `"required": ["ticket"],`, "", 1) // a message brings no ticket
		}
		if strings.HasPrefix(p, "connections/") {
			c = strings.Replace(c, "    tickets: {receiver: raw}\n", "    tickets: {receiver: raw}\n    chat: {receiver: web"+users+"}\n", 1)
			c = strings.Replace(c, "  channels: {reply: support-triage, shadow: support-triage-shadow}\n", "", 1)
		}
		return c
	})
}

// The owner turns an agent with a chat live by themselves: whom it is open to is theirs to say. The settings and the
// publication tell who sees it.
func TestWebChatLiveByOwner(t *testing.T) {
	e := newSettings(t)
	e.apply(t, chatFiles(t, "1.0.0", ""), "api", false)
	access := func() string {
		t.Helper()
		code, out := e.jane.do(t, "GET", setBase, nil, false)
		if code != http.StatusOK {
			t.Fatalf("settings: %d %v", code, out)
		}
		return jsonOf(out["access"])
	}
	if got := access(); got != `{"live":false,"sources":[{"connection":"support","groups":[],"source":"chat","users":[]}],"visible_to":"owner"}` {
		t.Fatalf("a new agent: %s", got)
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusCreated {
		t.Fatalf("the owner turns it live: %d %v", code, out)
	}
	if v, m := e.state(t); v != "1.0.1" || m != run.EffActive {
		t.Fatal(v, m)
	}
	if got := access(); !strings.HasPrefix(got, `{"live":true,`) {
		t.Fatalf("once live: %s", got)
	}

	// a version that names people is within what was granted; the next one that names nobody waits for the owner
	e.apply(t, chatFiles(t, "1.1.0", ", users: [john.roe]"), "api", false)
	if v, _ := e.state(t); v != "1.1.0" {
		t.Fatalf("a narrower version: runs %s", v)
	}
	if code, out := save(t, e.jane, status("1.1.0", "active")); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("the narrower one is granted: %d %v", code, out)
	}
	e.apply(t, chatFiles(t, "1.2.0", ""), "api", false)
	if v, _ := e.state(t); v == "1.2.0" {
		t.Fatal("a version that lets more people in runs before the owner looked")
	}
	if got := access(); !strings.Contains(got, `"users":["john.roe"]`) {
		t.Fatalf("the access is of the version that runs: %s", got)
	}

	stored, err := run.CurrentOf(tenant.Background(), e.pool, "ticket-triage")
	if err != nil {
		t.Fatal(err)
	}
	for exists, want := range map[bool]string{false: run.SeenByOwner, true: run.SeenByOrg} {
		testdb.OpenAgent(t, e.pool, "ticket-triage")
		got, err := run.PublishAccess(tenant.Background(), e.pool, "ticket-triage", exists, stored.Stored)
		if err != nil || got.VisibleTo != want || len(got.Sources) != 1 {
			t.Fatalf("the summary, exists %v: %+v %v", exists, got, err)
		}
	}
}

// The page that confirms a publication counts the sources: an agent without a chat has an empty list, never null.
func TestPublishAccessWithoutChat(t *testing.T) {
	pool := testdb.New(t)
	got, err := run.PublishAccess(tenant.Background(), pool, "digest", false, json.RawMessage(`{"connections":{"default":{"scenarios":["digest"]}},"scenarios":{"digest":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got); !strings.Contains(string(b), `"sources":[]`) {
		t.Fatalf("the summary: %s", b)
	}
}

// A token of a person is let in by the name and the groups of the person, not by a name of its own.
func TestTokenOfGroupMember(t *testing.T) {
	e, _ := setupObjectsWith(t, []string{"team"}, `{"reply":"hi"}`)
	ctx := tenant.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO api_token_owners (name, account_id, bound_by) VALUES ('hook', $1, $1)`, accountOf(t, e, "bob")); err != nil {
		t.Fatal(err)
	}
	try := func(want int) {
		t.Helper()
		if code, out := call(t, e, "POST", "/v1/agents/builder/objects", "hook-token", map[string]any{"connection": "platform"}); code != want {
			t.Fatalf("the token of bob: %d %v, want %d", code, out, want)
		}
	}
	try(http.StatusNotFound)
	if _, err := e.pool.Exec(ctx, `UPDATE sessions SET groups = '{team}' WHERE account_id = $1`, accountOf(t, e, "bob")); err != nil {
		t.Fatal(err)
	}
	try(http.StatusCreated)

	mailer(t, e) // its source names bob
	if code, out := call(t, e, "POST", "/v1/agents/mailer/conversations", "hook-token", map[string]any{"message_id": "m1", "text": "hi"}); code != http.StatusCreated {
		t.Fatalf("a talk by the token of bob: %d %v", code, out)
	}
}
