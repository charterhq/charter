package run_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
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
	for _, v := range got.Views {
		if v.Error != "" {
			t.Errorf("view %s: %s", v.ID, v.Error)
		}
	}
	// a filled design renders too: every view over a state with the design fields
	edit := func(v string) run.FieldEdit { return run.FieldEdit{Value: json.RawMessage(v), Rev: got.Rev} }
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{
		"need":     edit(`"needed"`),
		"outcomes": edit(`[{"id":"o1","what":"billing","kind":"result","value":"billing","cases":"c1"},{"id":"o2","what":"not sure","kind":"unknown","value":"unknown"},{"id":"o3","what":"old record"}]`),
		"remarks":  edit(`[{"id":"r1","text":"no priority yet"}]`),
		"gaps":     edit(`[{"id":"g1","what":"helpdesk webhooks"}]`),
		"inputs":   edit(`[{"id":"i1","what":"a new ticket"}]`),
		"actions":  edit(`[{"id":"a1","what":"assign the ticket","approval":"approval","risk_class":"reversible","rollback":"reassign"}]`),
		"load":     edit(`{"runs_per_day":"200","answer_within":"5 minutes"}`),
		"tools":    edit(`[{"id":"t1","tool":"helpdesk","functions":["assign"],"why":"assign tickets"}]`),
	}, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, err = eng.GetObject(ctx, obj.ID); err != nil {
		t.Fatal(err)
	}
	for _, v := range got.Views {
		if v.Error != "" {
			t.Errorf("view %s over a design: %s", v.ID, v.Error)
		}
	}
	if len(got.Views) == 0 {
		t.Fatal("no views in the snapshot")
	}
	// the checks of building the package and of publishing it render: they say what is missing, not a template error
	for _, a := range got.Actions {
		for _, p := range a.Problems {
			if strings.HasPrefix(p, "checks:") {
				t.Errorf("checks of %s: %s", a.Scenario, p)
			}
		}
		if a.Scenario == "describe" && !slices.Contains(a.Problems, `run "Design critic" first`) {
			t.Errorf("describe problems %q", a.Problems)
		}
	}
	for _, tr := range got.Transitions {
		for _, p := range tr.Problems {
			if strings.HasPrefix(p, "checks:") {
				t.Errorf("checks of the transition to %s: %s", tr.To, p)
			}
		}
	}
}
