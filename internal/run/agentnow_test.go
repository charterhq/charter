package run_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// A model that changes a published agent is told what the core knows: whether there is anything to publish, how the
// agent runs, when it starts next and how it ended last.
func TestAgentNow(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := writerPackage()
	in := p.Scenarios["intake"]
	in.Starts = []run.Start{{Scenario: run.PrepareAction, Label: "Prepare"}}
	p.Scenarios["intake"] = in
	applyPackage(t, pool, "1.0.0", p)
	const was = "Return the category"
	upload(t, pool, "alice", "", triage(t, "1.0.0", func(path, c string) string {
		switch path {
		case instructions:
			return c + "\n" + was + "\n"
		case "scenarios/classify/scenario.yml":
			return strings.Replace(c, "    - {type: event, source: tickets}\n", "    - {type: event, source: tickets}\n    - {type: schedule, source: morning, schedule: \"0 9 * * *\"}\n", 1)
		case "connections/support.yml":
			return strings.Replace(c, "    tickets: {receiver: raw}\n", "    tickets: {receiver: raw}\n    morning: {input: {ticket: {id: \"1\", subject: t, body: b}}}\n", 1)
		}
		return c
	}))
	model := &stub.Model{Outputs: []string{strings.Replace(editOp(instructions, was, was+" only"), "{", `{"_charter_start":[],`, 1), `{"reply":"ok","_charter_start":[]}`}}
	eng := startPublisherWith(t, pool, model)
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	type object struct {
		Next *run.NextStage `json:"next"`
		Base *run.AgentNow  `json:"base"`
	}
	seen := func(call int) object {
		t.Helper()
		var in struct {
			Object object `json:"object"`
		}
		if err := json.Unmarshal(model.InputAt(call), &in); err != nil || in.Object.Next == nil || in.Object.Base == nil {
			t.Fatalf("call %d: %v %s", call, err, model.InputAt(call))
		}
		return in.Object
	}
	for _, text := range []string{"shorter", "and now?"} {
		if status, why := say(t, pool, eng, id, conv.ID, text); status != run.StatusOK {
			t.Fatalf("%s: %s", status, why)
		}
	}
	first := seen(0)
	if first.Next.Open || len(first.Next.Problems) != 1 || !strings.Contains(first.Next.Problems[0], "nothing to publish") {
		t.Errorf("a draft without changes: %+v", first.Next)
	}
	if b := first.Base; b.Agent != "ticket-triage" || b.Version != "1.0.0" || b.LastRun != nil || len(b.Connections) != 1 || b.Connections[0].Mode != "shadow" {
		t.Errorf("the agent: %+v", b)
	}
	at, err := time.Parse(time.RFC3339, first.Base.Connections[0].NextRun)
	if err != nil || at.Hour() != 9 || at.Minute() != 0 || !at.After(time.Now()) || at.After(time.Now().Add(25*time.Hour)) {
		t.Errorf("the next run %v: %v", at, err)
	}
	if n := seen(1).Next; !n.Open || len(n.Problems) != 0 {
		t.Errorf("a draft with a change: %+v", n)
	}

	// a run of the agent itself, whatever came of it
	ran, _, err := eng.Accept(ctx, "ticket-triage", "classify", run.Envelope{DeliveryID: "one", Trigger: run.Trigger{Type: "event", Source: "tickets"}, Connection: "support",
		Initiator: run.Initiator{Kind: "system", ID: "test"}, Payload: json.RawMessage(`{"ticket":{"id":"1","subject":"t","body":"b"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	status := waitDone(t, pool, ran)
	if s, why := say(t, pool, eng, id, conv.ID, "how did it go?"); s != run.StatusOK {
		t.Fatalf("%s: %s", s, why)
	}
	if r := seen(model.CallCount() - 1).Base.LastRun; r == nil || r.Scenario != "classify" || r.Version != "1.0.0" || r.Status != status || r.At == "" {
		t.Errorf("the last run: %+v, it was %s", r, status)
	}
}
