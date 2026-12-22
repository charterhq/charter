package run_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// Story 4: the owner shows a wrong answer of their agent in its draft. The core reads what was said, keeps
// out what the person took away, and the one who writes agents sees it with this message and the next.
func TestFixThis(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	upload(t, pool, "alice", "", exampleFiles(t, "builder/scenarios/intake/eval/packages/release-notes", nil))
	model := &stub.Model{Outputs: []string{`{"answer":"In 5.0.","version":"5.0"}`, `{"answer":"Dark mode.","version":"5.0"}`, `{"reply":"seen"}`}}
	eng := startPublisherWith(t, pool, model)
	ctx, alice := tenant.Background(), access.ForAccount(people["alice"])

	talk, answer, _, _, err := eng.StartTalk(ctx, alice, "release-notes", talker("alice"), "m1", "When did CSV export ship?")
	if err != nil {
		t.Fatal(err)
	}
	if st := waitDone(t, pool, answer); st != run.StatusOK {
		t.Fatalf("the answer: %s", st)
	}
	big, _ := json.Marshal(strings.Repeat("x", 9000))
	if _, err := pool.Exec(ctx, `UPDATE conversation_messages SET parts = $2::jsonb || parts WHERE run_id = $1 AND role = 'agent'`, answer,
		`[{"type":"tool-call","id":"c1","tool":"notes.search","state":"output-available","input":{"q":"csv"},"output":`+string(big)+`},
		  {"type":"tool-call","id":"c2","tool":"crm.get","state":"output-available","input":{},"output":{"phone":"private-4711"}}]`); err != nil {
		t.Fatal(err)
	}
	id, _, err := eng.OpenAgentDraft(ctx, "release-notes", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	fix := func(object, conv string, ref run.QuoteRef) (string, error) {
		r, _, _, err := eng.Say(ctx, object, conv, uuid.NewString(), "alice", nil, "it was 4.7", run.Attachments{Quote: &ref})
		return r, err
	}

	// the talk of another person, another talk, a run of nothing, everything taken away
	other, elsewhere, _, _, err := eng.StartTalk(ctx, alice, "release-notes", talker("alice"), "m2", "and 5.0?")
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, elsewhere)
	for name, ref := range map[string]run.QuoteRef{
		"another person": {Conversation: talk, Run: answer, Account: people["bob"]},
		"no account":     {Conversation: talk, Run: answer},
		"another talk":   {Conversation: other, Run: answer, Account: people["alice"]},
		"no run":         {Conversation: talk, Run: uuid.NewString(), Account: people["alice"]},
		"not an id":      {Conversation: talk, Run: "x", Account: people["alice"]},
		"nothing left":   {Conversation: talk, Run: answer, Account: people["alice"], Omit: []string{"question", "answer", "c1", "c2"}},
	} {
		if _, err := fix(id, conv.ID, ref); !errors.Is(err, run.ErrQuote) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ref := run.QuoteRef{Conversation: talk, Run: answer, Account: people["alice"], Omit: []string{"c2"}}
	// an object that is the draft of no agent
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "plain", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fix(obj.ID, plain.ID, ref); !errors.Is(err, run.ErrQuote) {
		t.Errorf("a draft of nothing: %v", err)
	}

	r, err := fix(id, conv.ID, ref)
	if err != nil {
		t.Fatal(err)
	}
	if st := waitDone(t, pool, r); st != run.StatusOK {
		t.Fatalf("the fix: %s %s", st, runError(t, pool, r))
	}
	check := func(where string, q *run.Quote) {
		t.Helper()
		if q == nil || q.Agent != "release-notes" || q.RunID != answer || q.Question != "When did CSV export ship?" || !strings.Contains(q.Answer, "In 5.0.") ||
			len(q.Calls) != 1 || q.Calls[0].Tool != "notes.search" || !q.Calls[0].Truncated || len(q.Calls[0].Output) > 9000 {
			t.Fatalf("%s: %+v", where, q)
		}
	}
	in := func(i int) (m run.MessageInput) {
		t.Helper()
		if strings.Contains(string(model.InputAt(i)), "private-4711") {
			t.Fatal("what the person took away went to the model")
		}
		if err := json.Unmarshal(model.InputAt(i), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	check("the input", in(2).Message.Quote)
	msgs, err := eng.Messages(ctx, id, conv.ID, run.MessagePage{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(msgs, func(m run.MessageView) bool { return m.Text == "it was 4.7" })
	if i < 0 || len(msgs[i].Parts) != 1 || msgs[i].Parts[0].Type != "quote" {
		t.Fatalf("messages %+v", msgs)
	}
	check("the message", msgs[i].Parts[0].Quote)

	// the next message still knows what it was about, also when the talk is gone
	if _, err := pool.Exec(ctx, `DELETE FROM conversation_messages WHERE conversation = $1`, talk); err != nil {
		t.Fatal(err)
	}
	if st, why := say(t, pool, eng, id, conv.ID, "yes, do it"); st != run.StatusOK {
		t.Fatalf("%s %s", st, why)
	}
	next := in(3)
	i = slices.IndexFunc(next.History, func(m run.Turn) bool { return m.Quote != nil })
	if next.Message.Quote != nil || i < 0 {
		t.Fatalf("the next input: %+v", next)
	}
	check("the history", next.History[i].Quote)
}
