package run_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// partEvents are the parts the object's log carried, in order, as "type/id/state".
func partEvents(t *testing.T, evs []run.Event) []string {
	t.Helper()
	var out []string
	for _, e := range evs {
		if e.Type != "message.part" {
			continue
		}
		var d struct {
			MessageID string   `json:"message_id"`
			Part      run.Part `json:"part"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d.Part.Type+"/"+d.Part.ID+"/"+d.Part.State)
	}
	return out
}

// same says two JSON values are equal whatever their spacing.
func same(a json.RawMessage, b string) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

func lastAnswer(t *testing.T, eng *run.Engine, objID, convID string) run.MessageView {
	t.Helper()
	msgs, err := eng.Messages(tenant.Background(), objID, convID, run.MessagePage{})
	if err != nil {
		t.Fatal(err)
	}
	return msgs[len(msgs)-1]
}

// What the model does while it answers reaches people as parts of the answer: reasoning, each tool
// call and then its result in place of the call. The final text and the brief writes close it.
func TestAnswerParts(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	model := &stub.Model{
		Outputs: []string{`{"reply":"Found the panel.","state_ops":[{"op":"set","field":"work","value":"triage"}]}`},
		Steps: [][]driver.StepEvent{{
			{Kind: driver.ModelReasoned, ID: "r1", Text: "look at grafana first"},
			{Kind: driver.ToolCalled, ID: "t1", Tool: "grafana.search", Input: json.RawMessage(`{"q":"5xx"}`)},
			{Kind: driver.ToolAnswered, ID: "t1", Tool: "grafana.search", Output: json.RawMessage(`{"panels":1}`)},
			{Kind: driver.ToolCalled, ID: "t2", Tool: "loki.query", Input: json.RawMessage(`{"q":"gw"}`)},
			{Kind: driver.ToolAnswered, ID: "t2", Tool: "loki.query", Error: "timeout"},
		}},
	}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "hi", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}

	want := "reasoning/r1/ tool-call/t1/input-available tool-call/t1/output-available tool-call/t2/input-available tool-call/t2/output-error"
	if got := strings.Join(partEvents(t, events(t, eng, obj.ID)), " "); got != want {
		t.Fatalf("part events\n got %s\nwant %s", got, want)
	}

	ans := lastAnswer(t, eng, obj.ID, conv.ID)
	if ans.Status != "done" || ans.MessageID != "run-"+id || ans.Text != "Found the panel." || len(ans.Parts) != 5 {
		t.Fatalf("answer %+v", ans)
	}
	p := ans.Parts
	if p[0].Type != "reasoning" || p[0].Text != "look at grafana first" ||
		p[1].State != "output-available" || !same(p[1].Input, `{"q":"5xx"}`) || !same(p[1].Output, `{"panels":1}`) ||
		p[2].State != "output-error" || p[2].Error != "timeout" || !same(p[2].Input, `{"q":"gw"}`) ||
		p[3].Type != "text" || p[3].Text != "Found the panel." ||
		p[4].Tool != "brief.write" || !same(p[4].Input, `{"field":"work"}`) {
		t.Fatalf("parts %+v", p)
	}
}

// A retried step starts its answer over: the calls of the failed attempt do not stay in it, and the
// answer being written is not a turn of the history the model reads.
func TestAnswerPartsRetry(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	model := &stub.Model{
		Outputs: []string{`{"no_reply":true}`, `{"reply":"ok"}`},
		Steps:   [][]driver.StepEvent{{{Kind: driver.ToolCalled, ID: "t1", Tool: "x.y", Input: json.RawMessage(`{}`)}}},
	}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	id, _, _, _ := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "hi", run.Attachments{})
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	ans := lastAnswer(t, eng, obj.ID, conv.ID)
	if len(ans.Parts) != 1 || ans.Parts[0].Type != "text" || ans.Parts[0].Text != "ok" {
		t.Fatalf("parts after retry %+v", ans.Parts)
	}
	var in run.MessageInput
	if err := json.Unmarshal(model.Inputs[0], &in); err != nil {
		t.Fatal(err)
	}
	for _, turn := range in.History {
		if turn.Role == "agent" && turn.Text == "" {
			t.Fatalf("the open answer leaked into the history: %+v", in.History)
		}
	}
}

// A run that ends without an answer closes the one it opened as failed, so the chat does not wait.
func TestAnswerFailed(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	model := &stub.Model{Outputs: []string{`{"no_reply":true}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	id, _, _, _ := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "hi", run.Attachments{})
	if status := waitDone(t, pool, id); status != run.StatusInvalid {
		t.Fatalf("status %s", status)
	}
	if ans := lastAnswer(t, eng, obj.ID, conv.ID); ans.Status != "failed" || ans.MessageID != "run-"+id {
		t.Fatalf("answer %+v", ans)
	}
	types := eventTypes(events(t, eng, obj.ID))
	if n := len(types); n < 2 || types[n-2] != "message" || types[n-1] != "run:done" {
		t.Fatalf("the closed answer must come before the end of the run: %v", types)
	}
}
