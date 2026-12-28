package run_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

var talk = run.Scenario{Name: "talk", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "thread",
	OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`),
	Triggers:     []run.Trigger{{Type: "message", Source: "chat"}}}

func message(conv, id, author, text string) run.Envelope {
	return run.Envelope{
		DeliveryID: id, Trigger: run.Trigger{Type: "message", Source: "chat"}, Connection: "sre",
		Object: run.Object{Key: conv}, Initiator: run.Initiator{Kind: "human", ID: author},
		Conversation: &run.Conversation{ID: conv, MessageID: id, Author: author, Text: text},
		Payload:      json.RawMessage(`{}`),
	}
}

// Messages of one conversation are answered in order, each sees the earlier turns.
func TestConversationHistoryInOrder(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": talk},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{`{"reply":"first answer"}`, `{"reply":"second answer"}`, `{"reply":"other"}`}}
	eng, _, ch, _ := startEngine(t, pool, model)
	ctx := tenant.Background()

	var ids []string
	for i, text := range []string{"hello", "and then?"} {
		id, _, err := eng.Accept(ctx, "alert-triage", "talk", message("thread-1", fmt.Sprintf("m%d", i), "alice", text))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		if status := waitDone(t, pool, id); status != run.StatusOK {
			t.Fatalf("status %s", status)
		}
	}
	var second run.MessageInput
	if err := json.Unmarshal(model.InputAt(1), &second); err != nil {
		t.Fatal(err)
	}
	h := second.History
	if second.Message.Text != "and then?" || len(h) != 2 || h[0].Role != "user" || h[0].Text != "hello" ||
		h[1].Role != "agent" || h[1].Text != "first answer" {
		t.Fatalf("second turn input: %+v", second)
	}

	// another conversation starts empty
	id, _, err := eng.Accept(ctx, "alert-triage", "talk", message("thread-2", "m9", "bob", "hi"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	var other run.MessageInput
	_ = json.Unmarshal(model.InputAt(2), &other)
	if other.Conversation != "thread-2" || len(other.History) != 0 {
		t.Fatalf("other conversation: %+v", other)
	}
	if ch.PostCount() != 3 {
		t.Fatalf("posts %d", ch.PostCount())
	}
}

// Without memory: thread the model gets only the message.
func TestConversationWithoutMemory(t *testing.T) {
	pool := newDB(t)
	scn := talk
	scn.Memory = "none"
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{`{"reply":"ok"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	for i := 0; i < 2; i++ {
		id, _, err := eng.Accept(tenant.Background(), "alert-triage", "talk", message("t", fmt.Sprintf("m%d", i), "alice", "x"))
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, id)
	}
	var in run.MessageInput
	_ = json.Unmarshal(model.InputAt(1), &in)
	if len(in.History) != 0 {
		t.Fatalf("history without memory: %+v", in.History)
	}
}

func TestListeners(t *testing.T) {
	pool := newDB(t)
	p := run.Package{
		Scenarios: map[string]run.Scenario{"talk": talk, "triage": withTriggers(advise, alertsTrigger)},
		Connections: map[string]run.Connection{
			"sre": {Name: "sre", Scenarios: []string{"talk", "triage"}, Status: run.ConnActive,
				Triggers: map[string]run.ConnectionTrigger{"chat": {Channels: []string{"c1"}}, "alerts": {}}},
			"off": {Name: "off", Scenarios: []string{"talk"}, Status: run.ConnPaused,
				Triggers: map[string]run.ConnectionTrigger{"chat": {}}},
		},
	}
	p.Agent.Spec.Identities = []run.Identity{{System: "mattermost", Account: "sre-manager"}}
	applyPackage(t, pool, "1.0.0", p)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ls, err := eng.Listeners(tenant.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) != 1 || ls[0].Account != "sre-manager" || ls[0].Connection != "sre" || ls[0].Source != "chat" ||
		len(ls[0].Places) != 1 || ls[0].Places[0] != "c1" {
		t.Fatalf("listeners: %+v", ls)
	}
}

// A conversation with an act scenario: a turn without a draft is an answer; a draft waits for the
// buttons; a newer message replaces a pending draft; the approved draft runs exactly and the outcome
// goes to the thread.
func TestConversationDraftApproval(t *testing.T) {
	pool := newDB(t)
	intake := run.Scenario{Name: "intake", Level: 2, ModelClass: "c", Autonomy: "act", Memory: "thread",
		Action: "jira.create_issue", ActionInput: "draft", Approval: &run.Approval{Timeout: run.Duration(time.Hour)},
		OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`),
		Template:     `{{ .output.reply }}{{ define "done" }}Создана {{ .action.result.key }}{{ end }}{{ define "rejected" }}Не создаю{{ end }}`,
		Triggers:     []run.Trigger{{Type: "message", Source: "chat"}}}
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"intake": intake},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"intake"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{
		`{"reply":"что сделать?"}`,
		`{"reply":"черновик A","draft":{"summary":"A"}}`,
		`{"reply":"черновик B","draft":{"summary":"B"}}`,
	}}
	eng, tools, ch, _ := startEngine(t, pool, model)
	tools.Results = map[string]string{"jira.create_issue": `{"key":"SRE-1","ref":"SRE-1"}`}
	ctx := tenant.Background()
	say := func(id, text string) string {
		rid, _, err := eng.Accept(ctx, "alert-triage", "intake", message("th", id, "alice", text))
		if err != nil {
			t.Fatal(err)
		}
		return rid
	}

	r1 := say("m1", "заведи задачу")
	if status := waitDone(t, pool, r1); status != run.StatusOK {
		t.Fatalf("r1 %s", status)
	}
	if _, asked := ch.LastApproval(); asked {
		t.Fatal("no draft, no approval")
	}

	r2 := say("m2", "про диск")
	waitFor(t, "r2 asks for approval", func() bool { a, ok := ch.LastApproval(); return ok && a.RunID == r2 })
	if a, _ := ch.LastApproval(); a.Text != "черновик A" {
		t.Fatalf("approval text: %q", a.Text)
	}

	r3 := say("m3", "нет, про память")
	if status := waitDone(t, pool, r2); status != run.StatusCancelled {
		t.Fatalf("r2 must be superseded, got %s", status)
	}
	waitFor(t, "r3 asks for approval", func() bool { a, ok := ch.LastApproval(); return ok && a.RunID == r3 })
	var third run.MessageInput
	_ = json.Unmarshal(model.InputAt(2), &third)
	if n := len(third.History); n < 4 || third.History[n-1].Text != "черновик A" {
		t.Fatalf("the replaced draft is in the history: %+v", third.History)
	}

	var waitID, fp string
	if err := pool.QueryRow(ctx, `SELECT w.id, d.fingerprint FROM waits w JOIN drafts d ON d.id = w.draft_id
		WHERE w.run_id = $1 AND w.state = 'open'`, r3).Scan(&waitID, &fp); err != nil {
		t.Fatal(err)
	}
	if err := eng.Resolve(ctx, waitID, driver.Person{ID: "bob", Login: "bob"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, r3); status != run.StatusOK {
		t.Fatalf("r3 %s", status)
	}
	var args map[string]any
	if len(tools.Args) == 1 {
		_ = json.Unmarshal([]byte(tools.Args[0]), &args)
	}
	if len(tools.Args) != 1 || len(args) != 1 || args["summary"] != "B" {
		t.Fatalf("the approved draft runs exactly: %v", tools.Args)
	}
	if p, _ := ch.LastPost(); p.Text != "Создана SRE-1" {
		t.Fatalf("outcome: %q", p.Text)
	}
}

// A key pasted into a conversation with an agent that writes integrations (a scenario declares @trial)
// reaches neither the model nor the history of the conversation.
func TestConversationHidesKeys(t *testing.T) {
	pool := newDB(t)
	scn := talk
	scn.Tools = []string{run.BuiltinTrial}
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{`{"reply":"ok"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	const key = "sk-" + "proj-4fJk29dLqP0xVbN7wQe" // made up, in parts for secret scanners
	msg := message("t", "m1", "alice", "here is the key "+key)
	msg.Payload = json.RawMessage(`{"author":"alice","text":"here is the key ` + key + `"}`) // as a message comes from the UI and a channel
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "talk", msg)
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	var in run.MessageInput
	_ = json.Unmarshal(model.InputAt(0), &in)
	if strings.Contains(string(model.InputAt(0)), key) || !strings.Contains(in.Message.Text, run.HiddenKey) {
		t.Fatalf("the model got %s", model.InputAt(0))
	}
	var stored string
	if err := pool.QueryRow(tenant.Background(), `SELECT text FROM conversation_messages WHERE run_id = $1 AND role = 'user'`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var env string
	if err := pool.QueryRow(tenant.Background(), `SELECT envelope::text FROM runs WHERE id = $1`, id).Scan(&env); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, key) || strings.Contains(env, key) {
		t.Fatalf("kept: %q %q", stored, env)
	}
}

// The model reads the whole conversation while it fits, not a number of messages; what does not fit is said, and a strict
// input schema of a package takes the input all the same. A huge message does not push the others out.
func TestConversationHistoryBudget(t *testing.T) {
	pool := newDB(t)
	scn := talk
	scn.InputSchema = json.RawMessage(`{"type":"object","required":["message"],"additionalProperties":false,
		"properties":{"conversation":{"type":"string"},"message":{"type":"object"},"history":{"type":"array"}}}`)
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{`{"reply":"ok"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	say := func(conv, id string) (in run.MessageInput) {
		t.Helper()
		r, _, err := eng.Accept(ctx, "alert-triage", "talk", message(conv, id, "alice", "now"))
		if err != nil {
			t.Fatal(err)
		}
		if status := waitDone(t, pool, r); status != run.StatusOK {
			t.Fatalf("%s: status %s", conv, status)
		}
		// of the run: the model is asked for the notes of a long talk too
		if err := pool.QueryRow(ctx, `SELECT input FROM runs WHERE id = $1`, r).Scan(&in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	past := func(conv, text string, n int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, run_id, message_id)
			SELECT 'alert-triage', 'sre', $1, CASE WHEN n % 2 = 1 THEN 'user' ELSE 'agent' END, 'alice', n || ' ' || $2, NULL, '' FROM generate_series(1, $3::int) n`, conv, text, n); err != nil {
			t.Fatal(err)
		}
	}
	past("long", "a short message", 130)
	if in := say("long", "l1"); len(in.History) != 130 || in.Earlier != nil || !strings.HasPrefix(in.History[0].Text, "1 ") || !strings.HasPrefix(in.History[129].Text, "130 ") {
		t.Fatalf("130 short messages: %d turns, earlier %+v", len(in.History), in.Earlier)
	}
	past("endless", strings.Repeat("word ", 400), 130)
	if in := say("endless", "e1"); in.Earlier == nil || !in.Earlier.Missing || len(in.History) < 20 || len(in.History) > 40 || !strings.HasPrefix(in.History[len(in.History)-1].Text, "130 ") {
		t.Fatalf("a talk over the budget: %d turns, earlier %+v", len(in.History), in.Earlier)
	}
	past("pasted", "the name is Ann", 3)
	past("pasted", strings.Repeat("log line 17; ", 30_000), 1)
	past("pasted", "and then", 1)
	if in := say("pasted", "p1"); len(in.History) != 5 || in.History[0].Text != "1 the name is Ann" || !strings.Contains(in.History[3].Text, "are left out here") || in.Earlier != nil {
		t.Fatalf("a talk with a huge message: %d turns, earlier %+v", len(in.History), in.Earlier)
	}
}
