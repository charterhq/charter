package run_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

const bareSource = "    tickets: {receiver: raw}\n"

// mapOp is an answer that writes an event map with this path into the source of the example.
func mapOp(ticket string) string {
	b, _ := json.Marshal(map[string]any{"reply": "done", "state_ops": []map[string]string{{"op": "edit", "field": "package", "id": "connections/support.yml",
		"old": strings.TrimSuffix(bareSource, "\n"),
		"new": "    tickets:\n      receiver: raw\n      event:\n        input:\n          ticket: {path: " + ticket + "}"}}})
	return string(b)
}

// A map that leaves out a level of the event is sent back with the path as it is, and only for the owner of the
// draft: for others the core says nothing of what a system sent.
func TestEventMapIsCheckedByEvents(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", writerPackage())
	model := &stub.Model{}
	eng, _ := startPublisherOn(t, pool, model)
	draft := func() (string, string) {
		t.Helper()
		obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a new agent", nil, as("alice"))
		if err != nil {
			t.Fatal(err)
		}
		var items []map[string]string
		for _, f := range exampleFiles(t, "ticket-triage", nil) {
			items = append(items, map[string]string{"id": f.Path, "path": f.Path, "content": f.Content})
		}
		raw, _ := json.Marshal(items)
		if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: []byte(`"sorts tickets"`)}, "package": {Value: raw}}, "alice"); err != nil {
			t.Fatal(err)
		}
		conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
		if err != nil {
			t.Fatal(err)
		}
		return obj.ID, conv.ID
	}
	event := func(object, body string) {
		t.Helper()
		hook, err := (&webhook.Store{Pool: pool}).SetKey(ctx, webhook.Target{Object: uuid.MustParse(object), Connection: "support", Source: "tickets"}, webhook.ModeHeader, "whk_test", nil, as("alice"))
		if err != nil {
			t.Fatal(err)
		}
		hctx, w, err := eng.FindWebhook(ctx, hook)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.TakeEvent(hctx, w, nil, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	// say gives the status of the turn and the calls of the model it took
	say := func(object, conv, author string, outputs ...string) (string, string, int) {
		t.Helper()
		was := model.CallCount()
		model.Outputs = append(model.Outputs[:min(was, len(model.Outputs)):min(was, len(model.Outputs))], outputs...)
		id, _, _, err := eng.Say(ctx, object, conv, uuid.NewString(), author, nil, "it came", run.Attachments{Account: people[author]})
		if err != nil {
			t.Fatal(err)
		}
		return waitDone(t, pool, id), runError(t, pool, id), model.CallCount() - was
	}
	const sent = `{"data":{"issue":{"id":"T-1","subject":"a private matter","body":"x"}}}`
	wrong, right := mapOp("$.issue"), mapOp("$.data.issue")

	object, conv := draft()
	if s, why, calls := say(object, conv, "alice", wrong); s != run.StatusOK || calls != 1 {
		t.Fatalf("no event came, there is nothing to check by: %s %s, %d calls", s, why, calls)
	}

	object, conv = draft()
	event(object, sent)
	if s, why, calls := say(object, conv, "alice", wrong, right); s != run.StatusOK || calls != 2 {
		t.Fatalf("sent back once and right then: %s %s, %d calls", s, why, calls)
	}
	v, err := eng.GetObject(ctx, object)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(v.State["package"]); !strings.Contains(string(b), "$.data.issue") {
		t.Error("the right map is not in the draft")
	}

	object, conv = draft()
	event(object, sent)
	// the words of the answer stay, the map does not: the person is told that nothing was kept
	_, why, _ := say(object, conv, "alice", wrong, wrong, wrong, wrong)
	if !strings.Contains(why, "input.ticket: $.issue is not in the event, it has $.data.issue") || strings.Contains(why, "private") {
		t.Errorf("wrong every time: %s", why)
	}
	if v, err = eng.GetObject(ctx, object); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(v.State["package"]); strings.Contains(string(b), "$.issue") {
		t.Error("a wrong map is in the draft")
	}

	object, conv = draft()
	event(object, sent)
	exec(t, pool, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, 'bob', 'member', 'alice', $2)`, object, people["bob"])
	if s, why, calls := say(object, conv, "bob", wrong); s != run.StatusOK || calls != 1 || strings.Contains(why, "issue") {
		t.Errorf("a member who is not the owner: %s %s, %d calls", s, why, calls)
	}
}
