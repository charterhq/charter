package run_test

import (
	"context"
	"os"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// The reference builder talks with a person about a draft agent and fills the brief, on a stub model.
func TestBuilderExample(t *testing.T) {
	pool := newDB(t)
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Agent.Metadata
	if _, err := registry.Apply(context.Background(), pool, registry.Agent{Name: m.Name, Team: m.Team, Owner: m.Owner},
		m.Version, "local", stored); err != nil {
		t.Fatal(err)
	}
	model := &stub.Model{Outputs: []string{`{"reply":"Got it: the agent sorts incoming tickets. What starts it?","state_ops":[
		{"op":"set","field":"work","value":"Sorts incoming support tickets by category; today a person does it by hand."}]}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := context.Background()

	obj, err := eng.CreateObject(ctx, "builder", "platform", "Ticket sorting", nil, "alice")
	if err != nil {
		t.Fatal(err)
	}
	conv, opener, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil || opener.Text == "" {
		t.Fatalf("opener %+v err %v", opener, err)
	}
	runID, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "An agent that sorts our support tickets", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s: %s", status, runError(t, pool, runID))
	}
	got, err := eng.GetObject(ctx, obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State["work"] == nil {
		t.Fatalf("the brief is not filled: %v", got.State)
	}
}
