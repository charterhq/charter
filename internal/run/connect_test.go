package run_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

// The model of an agent that writes agents asks to connect what the draft declares and learns the state,
// never the key. How the last events were read it learns for anyone; what the system sent only for the
// creator of the draft, and that read is in the audit log.
func TestConnectInTalk(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := publishPackage()
	intake := p.Scenarios["intake"]
	intake.Tools, intake.MaxToolCalls = []string{run.BuiltinConnect}, 5
	p.Scenarios["intake"] = intake
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{}
	eng := startPublisherWith(t, pool, model)
	obj := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	opened, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	conv := opened.ID
	n := 0
	// say asks the model for one call and gives what the call answered
	say := func(author, args string) string {
		t.Helper()
		n++
		model.ToolCalls = append(model.ToolCalls, []stub.ToolCall{{Tool: run.ConnectTool, Args: args}})
		model.Outputs = append(model.Outputs, `{"reply":"ok"}`)
		id, _, _, err := eng.Say(ctx, obj.ID, conv, uuid.NewString(), author, nil, "connect it", run.Attachments{Account: people[author]})
		if err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("%s %s", s, runError(t, pool, id))
		}
		if !slices.Contains(model.Defs[n-1], run.ConnectTool) {
			t.Fatalf("the tool is not offered: %v", model.Defs[n-1])
		}
		return model.ToolResults[n-1][0]
	}
	const ask = `{"kind":"webhook","name":"support/tickets","note":"to hear of tickets"}`
	if got := say("alice", ask); !strings.Contains(got, `"state":"no_key"`) || !strings.Contains(got, obj.ID) || !strings.Contains(got, `"agent":"ticket-triage"`) {
		t.Fatalf("nothing connected: %s", got)
	}

	const key = "whk_MARKmarkMARK0123456789"
	target := webhook.Target{Object: uuid.MustParse(obj.ID), Connection: "support", Source: "tickets"}
	hook, err := (&webhook.Store{Pool: pool}).SetKey(ctx, target, webhook.ModeHeader, key, nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if got := say("alice", ask); !strings.Contains(got, `"state":"waiting"`) {
		t.Errorf("a key and no event: %s", got)
	}
	hctx, w, err := eng.FindWebhook(ctx, hook)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 500)
	if _, err := eng.TakeEvent(hctx, w, nil, []byte(`{"issue":{"key":"DEMO-1","text":"`+long+`"},"list":[1,2,3,4,5]}`)); err != nil {
		t.Fatal(err)
	}
	got := say("alice", ask)
	if !strings.Contains(got, `"state":"rejected"`) || !strings.Contains(got, `"reason":"input_schema"`) || !strings.Contains(got, `"key":"DEMO-1"`) ||
		strings.Contains(got, long) || !strings.Contains(got, "2 more") {
		t.Errorf("an event not understood: %s", got)
	}
	reads := func() int {
		return count(t, pool, `SELECT count(*) FROM audit_log WHERE action = 'webhook.body' AND actor_kind = 'agent' AND on_behalf_account::text = $1`, people["alice"].String())
	}
	if n := reads(); n != 1 {
		t.Errorf("%d reads in the log", n)
	}
	exec(t, pool, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, 'bob', 'member', 'alice', $2)`, obj.ID, people["bob"])
	if got := say("bob", ask); strings.Contains(got, "DEMO-1") || !strings.Contains(got, `"reason":"input_schema"`) || reads() != 1 {
		t.Errorf("bob learns what was sent: %s", got)
	}
	if got := say("alice", `{}`); !strings.Contains(got, `"connections":[{`) || strings.Contains(got, "DEMO-1") {
		t.Errorf("all of them: %s", got)
	}
	if got := say("alice", `{"kind":"webhook","name":"support/other"}`); !strings.Contains(got, "declares") || !strings.Contains(got, "support/tickets") {
		t.Errorf("not declared: %s", got)
	}
	// a tool the model made up is told to it, the run goes on
	n++
	model.ToolCalls, model.Outputs = append(model.ToolCalls, []stub.ToolCall{{Tool: "state_ops", Args: `{}`}}), append(model.Outputs, `{"reply":"ok"}`)
	id, _, _, err := eng.Say(ctx, obj.ID, conv, uuid.NewString(), "alice", nil, "and now", run.Attachments{Account: people["alice"]})
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Errorf("a made-up tool: %s %s, the model was told %v", s, runError(t, pool, id), model.ToolResults[n-1])
	}
	// the key went by the core alone
	for _, q := range []string{`SELECT count(*) FROM conversation_messages WHERE parts::text || text LIKE '%' || $1 || '%'`, `SELECT count(*) FROM run_step_bodies WHERE coalesce(input, '') || coalesce(output, '') LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM journal_events WHERE data::text LIKE '%' || $1 || '%'`} {
		if n := count(t, pool, q, key); n != 0 {
			t.Errorf("the key is kept in %d rows: %s", n, q)
		}
	}
	for _, in := range model.Inputs {
		if strings.Contains(string(in), key) {
			t.Error("the model got the key")
		}
	}
}

// An answer turned down and asked for again keeps the card of a connection, once, and drops the other calls.
func TestConnectSurvivesRetry(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", publishPackage())
	card := func(id string) []driver.StepEvent {
		in := json.RawMessage(`{"kind":"webhook","name":"support/tickets"}`)
		return []driver.StepEvent{{Kind: driver.ToolCalled, ID: id, Tool: run.ConnectTool, Input: in},
			{Kind: driver.ToolAnswered, ID: id, Tool: run.ConnectTool, Output: json.RawMessage(`{"kind":"webhook","name":"support/tickets","state":"no_key"}`)}}
	}
	other := []driver.StepEvent{{Kind: driver.ToolCalled, ID: "x", Tool: run.FilesTool, Input: json.RawMessage(`{}`)}, {Kind: driver.ToolAnswered, ID: "x", Tool: run.FilesTool, Output: json.RawMessage(`{}`)}}
	for name, second := range map[string][]driver.StepEvent{"not asked again": nil, "asked again": card("c2")} {
		t.Run(name, func(t *testing.T) {
			model := &stub.Model{Outputs: []string{`{"other":1}`, `{"reply":"ok"}`}, Steps: [][]driver.StepEvent{append(card("c1"), other...), second}}
			eng := startPublisherWith(t, pool, model)
			obj := draftWith(t, eng, "alice", nil)
			conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
			if err != nil {
				t.Fatal(err)
			}
			id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "connect it", run.Attachments{})
			if err != nil {
				t.Fatal(err)
			}
			if s := waitDone(t, pool, id); s != run.StatusOK || model.CallCount() != 2 {
				t.Fatalf("%s %s, %d calls", s, runError(t, pool, id), model.CallCount())
			}
			var tools []string
			if err := pool.QueryRow(ctx, `SELECT array_agg(p ->> 'tool') FROM conversation_messages, jsonb_array_elements(parts) p
				WHERE run_id = $1 AND role = 'agent' AND p ->> 'type' = 'tool-call'`, id).Scan(&tools); err != nil || !slices.Equal(tools, []string{run.ConnectTool}) {
				t.Errorf("the calls of the answer: %v %v", tools, err)
			}
		})
	}
}

// A draft that makes no package yet has nothing to connect: the model hears it as a state, not as a failure.
func TestConnectBeforePackage(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := publishPackage()
	intake := p.Scenarios["intake"]
	intake.Tools, intake.MaxToolCalls = []string{run.BuiltinConnect}, 5
	p.Scenarios["intake"] = intake
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{}
	eng := startPublisherWith(t, pool, model)
	obj := draftWith(t, eng, "alice", nil)
	opened, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	for i, args := range []string{`{}`, `{"kind":"webhook","name":"support/tickets"}`} {
		model.ToolCalls = append(model.ToolCalls, []stub.ToolCall{{Tool: run.ConnectTool, Args: args}})
		model.Outputs = append(model.Outputs, `{"reply":"ok"}`)
		id, _, _, err := eng.Say(ctx, obj.ID, opened.ID, uuid.NewString(), "alice", nil, "connect it", run.Attachments{Account: people["alice"]})
		if err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("%s %s", s, runError(t, pool, id))
		}
		got := model.ToolResults[i][0]
		if !strings.Contains(got, `"connections":[]`) || !strings.Contains(got, "no package yet") || strings.Contains(got, "template") {
			t.Errorf("%s: %s", args, got)
		}
	}
}
