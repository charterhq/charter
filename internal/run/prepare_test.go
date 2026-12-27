package run_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// preparePackage has a transition with a preparation: build writes the trigger from the work, check writes
// notes about it; "gap" in them holds the transition, "small" is only told.
func preparePackage() run.Package {
	p := transitionPackage()
	c := p.Connections["platform"]
	for _, s := range []run.ObjectAction{
		{Scenario: "build", Label: "Build", Reads: []string{"work"}, Writes: []string{"trigger"}, Checks: `{{if not .state.work}}no work yet{{end}}`},
		{Scenario: "check", Label: "Check", Reads: []string{"work", "trigger"}, Writes: []string{"notes"}},
	} {
		p.Scenarios[s.Scenario] = run.Scenario{Name: s.Scenario, Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
			Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}},
			Object:   &run.ScenarioObject{Label: s.Label, Reads: s.Reads, Writes: s.Writes}}
		p.Object.Actions = append(p.Object.Actions, s)
		c.Scenarios = append(c.Scenarios, s.Scenario)
	}
	// a scenario people start apart from the preparation: it writes what build reads
	p.Scenarios["other"] = run.Scenario{Name: "other", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
		OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
		Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}}, Object: &run.ScenarioObject{Label: "Other", Writes: []string{"work"}}}
	p.Object.Actions = append(p.Object.Actions, run.ObjectAction{Scenario: "other", Label: "Other", Writes: []string{"work"}})
	c.Scenarios = append(c.Scenarios, "other")
	p.Connections["platform"] = c
	tr := &p.Object.Transitions[0]
	tr.Checks = `{{if not .ran.check}}not checked{{"\n"}}{{end}}{{if .stale.build}}the work changed{{"\n"}}{{end}}{{if eq .state.notes "gap"}}an open gap{{end}}`
	tr.Prepare = &run.PrepareSpec{Label: "Prepare", Repair: "build", Notes: `{{if eq .state.notes "small"}}a small thing{{end}}`,
		Steps: []run.PrepareStep{{Scenario: "build", Label: "Building"}, {Scenario: "check", Label: "Checking"}}}
	return p
}

func says(field, value string) string {
	return `{"reply":"x","state_ops":[{"op":"set","field":"` + field + `","value":"` + value + `"}]}`
}

// prepareBench is an object ready for the preparation, on a model that answers in order.
func prepareBench(t *testing.T, model *stub.Model) (*run.Engine, func() run.ObjectView, func(string) []string, *pgxpool.Pool) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", preparePackage())
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	fill(t, eng, obj.ID, 0)
	view := func() run.ObjectView {
		t.Helper()
		v, err := eng.GetObject(ctx, obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ran := func(status string) []string {
		t.Helper()
		var out []string
		if err := pool.QueryRow(ctx, `SELECT coalesce(array_agg(scenario ORDER BY received_at), '{}') FROM runs WHERE object_id = $1 AND status = $2`, obj.ID, status).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return eng, view, ran, pool
}

// prepare presses the button and waits for the end.
func prepare(t *testing.T, eng *run.Engine, view func() run.ObjectView) run.ObjectView {
	t.Helper()
	if _, started, err := eng.StartPrepare(tenant.Background(), view().ID, "review", as("alice")); err != nil || !started {
		t.Fatalf("started %v: %v", started, err)
	}
	return prepareEnd(t, view)
}

func prepareEnd(t *testing.T, view func() run.ObjectView) run.ObjectView {
	t.Helper()
	var v run.ObjectView
	waitFor(t, "the preparation is over", func() bool {
		v = view()
		return v.Preparation != nil && v.Preparation.State != run.PrepareRunning
	})
	return v
}

// What the steps are made of is mended first, then they run again by themselves: nobody is left with an agent put
// together of what was wrong.
func TestPrepareFrom(t *testing.T) {
	eng, view, ran, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built"), says("notes", "fine"),
		says("work", "mended"), says("trigger", "built of it"), says("notes", "fine again")}})
	ctx := tenant.Background()
	if v := prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", v.Preparation)
	}
	if _, _, err := eng.StartPrepareFrom(ctx, view().ID, "review", "nothing", as("alice")); !errors.Is(err, run.ErrNoAction) {
		t.Fatalf("a scenario that is none: %v", err)
	}
	p, started, err := eng.StartPrepareFrom(ctx, view().ID, "review", "other", as("alice"))
	if err != nil || !started || p.First != "other" || p.Step != "other" {
		t.Fatalf("%+v %v %v", p, started, err)
	}
	if v := prepareEnd(t, view); v.Preparation.State != run.PrepareReady || v.State["work"] != "mended" || len(v.Transitions[0].Problems) != 0 {
		t.Fatalf("%+v %v %v", v.Preparation, v.State, v.Transitions[0].Problems)
	}
	ranAre(t, "the steps after it", ran("ok"), "build", "check", "other", "build", "check")
}

func edit(t *testing.T, eng *run.Engine, v run.ObjectView, field, value string) {
	t.Helper()
	raw, _ := json.Marshal(value)
	if _, err := eng.EditState(tenant.Background(), v.ID, map[string]run.FieldEdit{field: {Value: raw, Rev: v.Rev}}, "alice"); err != nil {
		t.Fatal(err)
	}
}

func ranAre(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: %v, want %v", what, got, want)
	}
}

// One command runs every step in order; what is done already is not run again, a change of what a step
// reads brings back that step and those after it; a small remark holds nothing and repairs nothing.
func TestPrepare(t *testing.T) {
	eng, view, ran, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built"), says("notes", "small"),
		says("notes", "fine"), says("trigger", "built again"), says("notes", "fine again")}})
	ctx := tenant.Background()
	if v := view(); v.Transitions[0].Prepare == nil || v.Transitions[0].Prepare.Label != "Prepare" || v.Transitions[0].Prepare.Notes != "" || v.Preparation != nil {
		t.Fatalf("before: %+v %+v", v.Transitions[0].Prepare, v.Preparation)
	}
	v := prepare(t, eng, view)
	if p := v.Preparation; p.State != run.PrepareReady || p.Repaired || p.By != "alice" || len(v.Transitions[0].Problems) != 0 {
		t.Fatalf("%+v, problems %v", p, v.Transitions[0].Problems)
	}
	ranAre(t, "steps", ran("ok"), "build", "check")
	ranAre(t, "notes", v.Transitions[0].Notes, "a small thing")

	if p, started, err := eng.StartPrepare(ctx, v.ID, "review", as("alice")); err != nil || started || p.State != run.PrepareReady {
		t.Fatalf("nothing to do: %+v %v %v", p, started, err)
	}
	edit(t, eng, v, "trigger", "by hand")
	prepare(t, eng, view)
	ranAre(t, "after a change of what check reads", ran("ok"), "build", "check", "check")
	edit(t, eng, view(), "work", "more work")
	prepare(t, eng, view)
	ranAre(t, "after a change of what build reads", ran("ok"), "build", "check", "check", "build", "check")
	if _, _, err := eng.StartPrepare(ctx, v.ID, "elsewhere", as("alice")); !errors.Is(err, run.ErrNoPreparation) {
		t.Fatalf("another transition: %v", err)
	}
}

// What holds the transition is repaired once and checked once more; a repair that helps stays, one that
// does not is taken back to the letter.
func TestPrepareRepairsOnce(t *testing.T) {
	t.Run("helps", func(t *testing.T) {
		eng, view, ran, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "bad"), says("notes", "gap"), says("trigger", "good"), says("notes", "fine")}})
		v := prepare(t, eng, view)
		if p := v.Preparation; p.State != run.PrepareReady || !p.Repaired || p.Restored || v.State["trigger"] != "good" {
			t.Fatalf("%+v %v", p, v.State)
		}
		ranAre(t, "steps", ran("ok"), "build", "check", "build", "check")
	})
	t.Run("does not", func(t *testing.T) {
		eng, view, ran, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "first"), says("notes", "gap"), says("trigger", "worse"), says("notes", "gap"),
			says("trigger", "third"), says("notes", "fine")}})
		v := prepare(t, eng, view)
		p := v.Preparation
		if p.State != run.PrepareBlocked || !p.Repaired || !p.Restored || v.State["trigger"] != "first" || v.State["notes"] != "gap" {
			t.Fatalf("%+v %v", p, v.State)
		}
		ranAre(t, "problems", p.Problems, "an open gap")
		ranAre(t, "steps", ran("ok"), "build", "check", "build", "check")
		for _, a := range v.Actions {
			if a.Stale {
				t.Errorf("%s is stale after the way back", a.Scenario)
			}
		}
		// the next command has a repair of its own
		if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady || v.State["trigger"] != "third" {
			t.Fatalf("%+v %v", v.Preparation, v.State)
		}
	})
}

// Two commands at once are one preparation.
func TestPrepareTwice(t *testing.T) {
	eng, view, ran, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built"), says("notes", "fine")}})
	id := view().ID
	var wg sync.WaitGroup
	var mu sync.Mutex
	n := 0
	ids := map[string]bool{}
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, started, err := eng.StartPrepare(tenant.Background(), id, "review", as("alice"))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if started {
				n++
				ids[p.ID] = true
			}
		}()
	}
	wg.Wait()
	prepareEnd(t, view)
	if n != 1 || len(ids) != 1 {
		t.Fatalf("started %d times", n)
	}
	ranAre(t, "steps", ran("ok"), "build", "check")
}

// A person stops it, or changes what its steps read: the step is cut, writes nothing over the change, and
// the next command starts anew at once.
func TestPrepareStops(t *testing.T) {
	for name, stop := range map[string]func(*testing.T, *run.Engine, run.ObjectView){
		"by hand": func(t *testing.T, eng *run.Engine, v run.ObjectView) {
			p, err := eng.StopPrepare(tenant.Background(), v.ID, as("alice"))
			if err != nil || p.State != run.PrepareStopped || p.Reason != "" {
				t.Fatalf("%+v %v", p, err)
			}
			if _, err := eng.StopPrepare(tenant.Background(), v.ID, as("alice")); !errors.Is(err, run.ErrNoPreparation) {
				t.Fatalf("again: %v", err)
			}
		},
		"by a change": func(t *testing.T, eng *run.Engine, v run.ObjectView) { edit(t, eng, v, "trigger", "by hand") },
	} {
		t.Run(name, func(t *testing.T) {
			model := &stub.Model{Block: true, Outputs: []string{says("trigger", "late"), says("trigger", "built"), says("notes", "fine")}}
			eng, view, ran, pool := prepareBench(t, model)
			ctx := tenant.Background()
			if _, _, err := eng.StartPrepare(ctx, view().ID, "review", as("alice")); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the model is asked", func() bool { return model.CallCount() > 0 })
			// a field no step reads does not matter
			if v := view(); v.Fields != nil {
				if _, err := eng.EditState(ctx, v.ID, map[string]run.FieldEdit{"cases": {Value: json.RawMessage(`[{"id":"c8","came":"net"},{"id":"c9","came":"cpu"}]`), Rev: v.Rev}}, "alice"); err != nil {
					t.Fatal(err)
				}
			}
			if v := view(); v.Preparation.State != run.PrepareRunning {
				t.Fatalf("stopped by another field: %+v", v.Preparation)
			}
			stop(t, eng, view())
			v := view()
			var actor string
			if err := pool.QueryRow(ctx, `SELECT actor_kind || ':' || coalesce(actor_token, '') || ':' || coalesce(actor_account::text, '') FROM audit_log
				WHERE action = 'run.cancel' AND target = $1`, v.Preparation.RunID).Scan(&actor); err != nil {
				t.Fatal(err)
			}
			if want := map[string]string{"by hand": "person::" + people["alice"].String(), "by a change": "system:charter:"}[name]; actor != want {
				t.Errorf("the run was cancelled by %q, want %q", actor, want)
			}
			var stops int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE target = $1 AND action = 'object.prepare_stop' AND actor_kind = 'person'`, v.ID).Scan(&stops); err != nil || (stops == 1) != (name == "by hand") {
				t.Fatalf("%d stops in the log: %v", stops, err)
			}
			if v.Preparation.State != run.PrepareStopped || name == "by a change" && v.Preparation.Reason != run.PrepareChanged {
				t.Fatalf("%+v", v.Preparation)
			}
			before := v.State["trigger"]
			waitFor(t, "the step is cut", func() bool { return len(ran("cancelled")) == 1 })
			if v = view(); v.State["trigger"] != before || v.Preparation.State != run.PrepareStopped {
				t.Fatalf("the cut step left something: %v %+v", v.State, v.Preparation)
			}
			if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
				t.Fatalf("%+v", v.Preparation)
			}
		})
	}
}

// A step that fails ends the preparation with its reason and spends no repair; one that may not start says why.
func TestPrepareFails(t *testing.T) {
	eng, view, _, _ := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built")}, Errors: []error{nil, driver.ErrRejected}})
	v := prepare(t, eng, view)
	if p := v.Preparation; p.State != run.PrepareFailed || p.Step != "check" || p.Repaired || p.Reason != run.PrepareError || p.Detail == "" {
		t.Fatalf("%+v", p)
	}
	edit(t, eng, v, "work", "")
	var notReady *run.NotReadyError
	var incomplete *run.IncompleteError
	_, _, err := eng.StartPrepare(tenant.Background(), v.ID, "review", as("alice"))
	if !errors.As(err, &notReady) && !errors.As(err, &incomplete) {
		t.Fatalf("nothing to work from: %v", err)
	}
	if v = view(); v.Preparation.State != run.PrepareFailed {
		t.Fatalf("a refusal writes nothing: %+v", v.Preparation)
	}
	seen := 0
	for _, e := range events(t, eng, v.ID) {
		if e.Type == "prepare" {
			seen++
			if strings.Contains(string(e.Data), `"id":""`) {
				t.Errorf("event %s", e.Data)
			}
		}
	}
	if seen != 3 {
		t.Errorf("%d events: start, second step, end", seen)
	}
}

// In a conversation the model starts the preparation as it does a scenario; it sees what holds the next stage
// from the core. An answer that changes what the steps work with while they run starts them anew at once.
func TestPrepareFromConversation(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := preparePackage()
	in := p.Scenarios["intake"]
	in.Starts = []run.Start{{Scenario: run.PrepareAction, Label: "Prepare"}}
	p.Scenarios["intake"] = in
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Outputs: []string{
		`{"reply":"On it","_charter_start":["@prepare"]}`, says("trigger", "built"), says("notes", "fine"),
		`{"reply":"Again","_charter_start":["@prepare"],"state_ops":[{"op":"set","field":"work","value":"other work"}]}`, says("trigger", "rebuilt"), says("notes", "good"),
		`{"reply":"Ready","_charter_start":[]}`,
	}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "Triage", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	fill(t, eng, obj.ID, 0)
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "Mine", "alice")
	if err != nil {
		t.Fatal(err)
	}
	say := func(text string) {
		t.Helper()
		id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, text, "alice", nil, text, run.Attachments{Account: people["alice"]})
		if err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("%s %s", s, runError(t, pool, id))
		}
	}
	ready := func(trigger string) {
		t.Helper()
		waitFor(t, "ready with "+trigger, func() bool {
			v, err := eng.GetObject(ctx, obj.ID)
			return err == nil && v.Preparation != nil && v.Preparation.State == run.PrepareReady && v.State["trigger"] == trigger
		})
	}
	next := func(call int) run.NextStage {
		t.Helper()
		var in struct {
			Object struct {
				Next *run.NextStage `json:"next"`
			} `json:"object"`
		}
		if err := json.Unmarshal(model.InputAt(call), &in); err != nil || in.Object.Next == nil {
			t.Fatalf("call %d has no next stage: %s", call, model.InputAt(call))
		}
		return *in.Object.Next
	}
	say("prepare it")
	ready("built")
	say("the work is another")
	ready("rebuilt")
	say("and now?")
	if n := next(0); n.Open || !slices.Equal(n.Problems, []string{"not checked"}) || n.Preparation != "" {
		t.Errorf("before: %+v", n)
	}
	if n := next(6); !n.Open || len(n.Problems) != 0 || n.Preparation != run.PrepareReady {
		t.Errorf("after: %+v", n)
	}
	var starts int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE target = $1 AND action = 'object.prepare' AND actor_kind = 'agent'`, obj.ID).Scan(&starts); err != nil || starts != 2 {
		t.Errorf("%d starts in the log: %v", starts, err)
	}
}

// A change by the conversation cuts the step that is under way, and the same answer starts it anew.
func TestPrepareRestartsUnderAChange(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := preparePackage()
	in := p.Scenarios["intake"]
	in.Starts = []run.Start{{Scenario: run.PrepareAction, Label: "Prepare"}}
	p.Scenarios["intake"] = in
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Block: true, Outputs: []string{"never",
		`{"reply":"Again","_charter_start":["@prepare"],"state_ops":[{"op":"set","field":"work","value":"other work"}]}`, says("trigger", "rebuilt"), says("notes", "good")}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "Triage", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	fill(t, eng, obj.ID, 0)
	first, _, err := eng.StartPrepare(ctx, obj.ID, "review", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the model is asked", func() bool { return model.CallCount() > 0 })
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "Mine", "alice")
	if err != nil {
		t.Fatal(err)
	}
	id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "the work is another", run.Attachments{Account: people["alice"]})
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Fatalf("%s %s", s, runError(t, pool, id))
	}
	waitFor(t, "the second preparation is ready", func() bool {
		v, err := eng.GetObject(ctx, obj.ID)
		return err == nil && v.Preparation.ID != first.ID && v.Preparation.State == run.PrepareReady && v.State["trigger"] == "rebuilt"
	})
}

// A preparation nobody led on, as when a core of an earlier release ended the run of its step, is shown as
// interrupted and starts again.
func TestPrepareInterrupted(t *testing.T) {
	eng, view, _, pool := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built"), says("notes", "fine")}})
	ctx := tenant.Background()
	v := prepare(t, eng, view)
	if _, err := pool.Exec(ctx, `UPDATE object_events SET data = jsonb_set(data, '{state}', '"running"') WHERE object_id = $1 AND type = 'prepare'
		AND data ->> 'state' = 'ready'`, v.ID); err != nil {
		t.Fatal(err)
	}
	if p := view().Preparation; p.State != run.PrepareStopped || p.Reason != run.PrepareInterrupted {
		t.Fatalf("%+v", p)
	}
	edit(t, eng, view(), "trigger", "by hand")
	if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", v.Preparation)
	}
}

// The core that ran a step goes away right after it, or in the middle of it: the next one takes the preparation
// to its end, a step that is done is not run again.
func TestPrepareOnAnotherCore(t *testing.T) {
	for name, atOnce := range map[string]bool{"between the steps": false, "in the middle of a step": true} {
		t.Run(name, func(t *testing.T) {
			pool, ctx := newDB(t), tenant.Background()
			applyPackage(t, pool, "1.0.0", preparePackage())
			g := newGate()
			model := &stub.Model{Outputs: []string{says("trigger", "built")}}
			drv, _, _, _ := stub.Set(model)
			drv.Model = gatedModel{Model: model, g: g}
			old := engineOf(t, pool, drv)
			obj, err := old.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
			if err != nil {
				t.Fatal(err)
			}
			fill(t, old, obj.ID, 0)
			if _, _, err := old.StartPrepare(ctx, obj.ID, "review", as("alice")); err != nil {
				t.Fatal(err)
			}
			g.came(t)
			ended := drain(old, atOnce)
			outputs := []string{says("notes", "fine")}
			if atOnce {
				outputs = append([]string{says("trigger", "built")}, outputs...)
			} else {
				close(g.out)
			}
			drained(t, ended)
			next := &stub.Model{Outputs: outputs}
			eng, _, _, _ := startEngine(t, pool, next)
			v := prepareEnd(t, func() run.ObjectView {
				v, err := eng.GetObject(ctx, obj.ID)
				if err != nil {
					t.Fatal(err)
				}
				return v
			})
			if v.Preparation.State != run.PrepareReady || v.State["trigger"] != "built" || v.State["notes"] != "fine" || next.CallCount() != len(outputs) {
				t.Fatalf("%+v %v, the next core asked the model %d times", v.Preparation, v.State, next.CallCount())
			}
			if n := count(t, pool, `SELECT count(*) FROM runs WHERE object_id = $1`, obj.ID); n != 2 {
				t.Fatalf("%d runs", n)
			}
		})
	}
}

// The way back does not lean on the events of the state: they are dropped with age, and a field without one is
// not a field that was empty.
func TestPrepareTakesBackWithoutOldEvents(t *testing.T) {
	eng, view, _, pool := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "first"), says("notes", "gap"), says("trigger", "worse"), says("notes", "gap"),
		says("trigger", "worse"), says("notes", "gap")}})
	v := prepare(t, eng, view)
	if _, err := pool.Exec(tenant.Background(), `DELETE FROM object_events WHERE object_id = $1 AND type = 'state'`, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = prepare(t, eng, view); v.State["trigger"] != "first" || v.State["notes"] != "gap" || v.State["work"] == nil || v.Preparation.State != run.PrepareBlocked ||
		!slices.Equal(v.Preparation.Problems, []string{"an open gap"}) || v.Preparation.Rev != v.Rev {
		t.Fatalf("%+v %v", v.Preparation, v.State)
	}
}

// A scenario apart from the preparation that writes what a step reads makes the step stale, and stops the
// preparation that goes on.
func TestPrepareSeesOtherScenarios(t *testing.T) {
	eng, view, ran, pool := prepareBench(t, &stub.Model{Outputs: []string{says("trigger", "built"), says("notes", "fine"), says("work", "from elsewhere"),
		says("trigger", "again"), says("notes", "fine")}})
	v := prepare(t, eng, view)
	id, err := eng.StartObjectRun(tenant.Background(), v.ID, "other", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	if v = view(); !slices.Contains(v.Transitions[0].Problems, "the work changed") {
		t.Fatalf("nothing holds the transition: %v", v.Transitions[0].Problems)
	}
	if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", v.Preparation)
	}
	ranAre(t, "steps", ran("ok"), "build", "check", "other", "build", "check")
}

// Between two attempts of a failed call the run has no open stage: a stop cuts it all the same, and the
// preparation starts again at once.
func TestPrepareStopsBetweenAttempts(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", preparePackage())
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{"never", says("trigger", "built"), says("notes", "fine")}, Errors: []error{errors.New("the gateway is away")}})
	cfg := testConfig()
	cfg.RetryPolicy = laterRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(ctx) })
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	fill(t, eng, obj.ID, 0)
	p, _, err := eng.StartPrepare(ctx, obj.ID, "review", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run waits for its next attempt", func() bool {
		return count(t, pool, `SELECT count(*) FROM river_job WHERE args ->> 'run_id' = $1 AND state IN ('retryable', 'scheduled')`, p.RunID) == 1
	})
	if _, err := eng.StopPrepare(ctx, obj.ID, as("alice")); err != nil {
		t.Fatal(err)
	}
	view := func() run.ObjectView {
		v, err := eng.GetObject(ctx, obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", v.Preparation)
	}
	if status := waitDone(t, pool, p.RunID); status != run.StatusCancelled {
		t.Fatalf("the stopped run is %s", status)
	}
}

// An answer that never passes the checks ends the preparation as invalid: the draft is as it was, what was wrong
// is told apart from the reason, and the next command begins anew.
func TestPrepareInvalidStep(t *testing.T) {
	bad := `{"reply":"x","state_ops":[{"op":"set","field":"notes","value":"not mine to write"}]}`
	eng, view, _, _ := prepareBench(t, &stub.Model{Outputs: []string{bad, bad, bad, says("trigger", "built"), says("notes", "fine")}})
	before := view()
	v := prepare(t, eng, view)
	if p := v.Preparation; p.State != run.PrepareFailed || p.Reason != run.PrepareInvalid || !strings.HasPrefix(p.Detail, "this scenario may change only") || p.Repaired {
		t.Fatalf("%+v", p)
	}
	if v.Rev != before.Rev || v.State["trigger"] != before.State["trigger"] {
		t.Fatalf("the draft changed: %v", v.State)
	}
	if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", v.Preparation)
	}
}

// A step that runs once is not repeated after the answers to it, a change of what it reads stops the
// preparation only while it runs, and its open questions hold the next step.
func TestPrepareStepOnce(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := preparePackage()
	p.Scenarios["review"] = run.Scenario{Name: "review", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
		OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
		Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}}, Object: &run.ScenarioObject{Label: "Review", Writes: []string{"notes"}}}
	p.Object.Actions = append(p.Object.Actions, run.ObjectAction{Scenario: "review", Label: "Review", Writes: []string{"notes"}})
	for i, a := range p.Object.Actions {
		if a.Scenario == "build" {
			p.Object.Actions[i].Checks = `{{if eq .state.notes "a question"}}the review asks you something{{end}}`
		}
	}
	c := p.Connections["platform"]
	c.Scenarios = append(c.Scenarios, "review")
	p.Connections["platform"] = c
	pr := p.Object.Transitions[0].Prepare
	pr.Steps = append([]run.PrepareStep{{Scenario: "review", Label: "Reviewing", Once: true}}, pr.Steps...)
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Outputs: []string{says("notes", "a question"), says("trigger", "built"), says("notes", "fine"), says("trigger", "again"), says("notes", "fine")}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	fill(t, eng, obj.ID, 0)
	view := func() run.ObjectView {
		v, err := eng.GetObject(ctx, obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := prepare(t, eng, view)
	if p := v.Preparation; p.State != run.PrepareBlocked || !slices.Equal(p.Problems, []string{"the review asks you something"}) || p.Repaired {
		t.Fatalf("%+v", p)
	}
	edit(t, eng, v, "notes", "answered")
	edit(t, eng, view(), "work", "better work")
	if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady || model.CallCount() != 3 {
		t.Fatalf("%+v after %d calls", v.Preparation, model.CallCount())
	}
	edit(t, eng, v, "work", "other work")
	if v = prepare(t, eng, view); v.Preparation.State != run.PrepareReady || model.CallCount() != 5 {
		t.Fatalf("%+v after %d calls", v.Preparation, model.CallCount())
	}
}
