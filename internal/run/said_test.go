package run_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/schema"
	"github.com/charterhq/charter/internal/tenant"
)

// startsPackage lets the conversation start the critic, which waits for a trigger in the state.
func startsPackage() run.Package {
	p := reviewPackage()
	in := p.Scenarios["intake"]
	in.Starts = []run.Start{{Scenario: "critique", Label: "Critic", Description: "looks for gaps"}}
	p.Scenarios["intake"] = in
	p.Object.Actions[0].Checks = `{{if not .state.trigger}}no trigger yet{{end}}`
	return p
}

// The person agrees, the answer lists the critic, and the critic runs over the state this answer leaves, on
// behalf of the person. An answer without the field, and one that starts what is not ready, go back.
func TestStartFromConversation(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", startsPackage())
	model := &stub.Model{Outputs: []string{
		`{"reply":"Sent it to the critic"}`,
		`{"reply":"Sent it","_charter_start":["critique"]}`,
		`{"reply":"The critic looks","_charter_start":["critique"],"state_ops":[{"op":"set","field":"work","value":"triage"},{"op":"set","field":"trigger","value":"an alert"}]}`,
		`{"reply":"ok","state_ops":[{"op":"set","field":"notes","value":"fine"}]}`,
		`{"reply":"Nothing to start","_charter_start":[]}`,
	}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "Triage", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "Mine", "alice")
	if err != nil {
		t.Fatal(err)
	}
	say := func(text string) string {
		t.Helper()
		id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, uuid.NewString(), "alice", nil, text, run.Attachments{Account: people["alice"]})
		if err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("%s %s", s, runError(t, pool, id))
		}
		return id
	}
	id := say("go ahead")
	var started string
	var n int
	if err := pool.QueryRow(ctx, `SELECT min(id::text), count(*) FROM runs WHERE object_id = $1 AND scenario = 'critique'`, obj.ID).Scan(&started, &n); err != nil || n != 1 {
		t.Fatalf("one run of the critic, got %d: %v", n, err)
	}
	if s := waitDone(t, pool, started); s != run.StatusOK {
		t.Fatalf("the critic: %s %s", s, runError(t, pool, started))
	}
	var in struct {
		Object struct {
			State   map[string]any   `json:"state"`
			Actions []run.ActionView `json:"actions"`
		} `json:"object"`
	}
	if err := json.Unmarshal(model.InputAt(0), &in); err != nil || len(in.Object.Actions) != 1 || !slices.Equal(in.Object.Actions[0].Problems, []string{"no trigger yet"}) {
		t.Fatalf("the model does not see what it may start: %s", model.InputAt(0))
	}
	if err := json.Unmarshal(model.InputAt(3), &in); err != nil || in.Object.State["work"] != "triage" {
		t.Fatalf("the critic read the state before the answer: %s", model.InputAt(3))
	}
	var initiator, action, actor, onBehalf, output string
	if err := pool.QueryRow(ctx, `SELECT envelope -> 'initiator' ->> 'account', output::text FROM runs WHERE id = $1`, started).Scan(&initiator, &output); err != nil || initiator != people["alice"].String() {
		t.Fatalf("initiator %s: %v", initiator, err)
	}
	if err := pool.QueryRow(ctx, `SELECT action, actor_kind, on_behalf_account::text FROM audit_log WHERE target = $1 AND action = 'object.run'`, obj.ID).Scan(&action, &actor, &onBehalf); err != nil ||
		actor != "agent" || onBehalf != people["alice"].String() {
		t.Fatalf("audit %s %s for %s: %v", action, actor, onBehalf, err)
	}
	if err := pool.QueryRow(ctx, `SELECT output::text FROM runs WHERE id = $1 AND said IS NULL`, id).Scan(&output); err != nil || strings.Contains(output, "_charter_") {
		t.Fatalf("the fields of the core stay in the run: %s %v", output, err)
	}
	msgs, _ := eng.Messages(ctx, obj.ID, conv.ID, run.MessagePage{})
	card := func(m run.MessageView) *run.Part {
		for i := range m.Parts {
			if m.Parts[i].Tool == run.StartTool {
				return &m.Parts[i]
			}
		}
		return nil
	}
	if p := card(msgs[len(msgs)-1]); p == nil || p.State != "output-available" || !strings.Contains(string(p.Output), started) || !strings.Contains(string(p.Input), "Critic") {
		t.Fatalf("the answer shows the start: %+v", msgs[len(msgs)-1].Parts)
	}
	if p := card(msgs[len(msgs)-1]); !strings.Contains(string(p.Output), `"status": "ok"`) {
		t.Fatalf("the card does not say how it ended: %s", p.Output)
	}
	if model.Calls != 4 {
		t.Fatalf("%d calls of the model", model.Calls)
	}
	say("thanks")
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM runs WHERE object_id = $1 AND scenario = 'critique'`, obj.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("an empty list starts nothing: %d %v", n, err)
	}
	if v, _ := eng.GetObject(ctx, obj.ID); v.Conversations[0].Title != "Mine" || v.Title != "Triage" {
		t.Fatalf("names of people: %q %q", v.Title, v.Conversations[0].Title)
	}
}

// An offer is a button: the run starts by the press of a person, once, and its card tells how it ended.
func TestOfferInConversation(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyPackage(t, pool, "1.0.0", startsPackage())
	model := &stub.Model{Outputs: []string{
		`{"reply":"Shall the critic look?","_charter_start":[],"_charter_offer":["critique"],"state_ops":[{"op":"set","field":"trigger","value":"an alert"}]}`,
		`{"reply":"ok","state_ops":[]}`,
	}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "Triage", map[string]any{"team": "sre"}, as("alice"))
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "Mine", "alice")
	if err != nil {
		t.Fatal(err)
	}
	answer, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "an alert starts it", run.Attachments{Account: people["alice"]})
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, answer); s != run.StatusOK {
		t.Fatalf("%s %s", s, runError(t, pool, answer))
	}
	card := func() run.Part {
		msgs, _ := eng.Messages(ctx, obj.ID, conv.ID, run.MessagePage{})
		m := msgs[len(msgs)-1]
		return m.Parts[slices.IndexFunc(m.Parts, func(p run.Part) bool { return p.Tool == run.StartTool })]
	}
	if p := card(); p.State != "input-available" || p.Output != nil {
		t.Fatalf("offered: %+v", p)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM runs WHERE scenario = 'critique'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("an offer starts nothing: %d %v", n, err)
	}
	other, _ := eng.CreateObject(ctx, "alert-triage", "platform", "Other", map[string]any{"team": "sre"}, as("bob"))
	fill(t, eng, other.ID, 0)
	if _, err := eng.StartOffered(ctx, other.ID, "critique", answer, as("bob")); !errors.Is(err, run.ErrNoAction) {
		t.Fatalf("an answer about another object: %v", err)
	}
	id, err := eng.StartOffered(ctx, obj.ID, "critique", answer, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Fatalf("%s %s", s, runError(t, pool, id))
	}
	if p := card(); !strings.Contains(string(p.Output), id) || !strings.Contains(string(p.Output), `"status": "ok"`) {
		t.Fatalf("done: %s", p.Output)
	}
	if _, err := eng.StartOffered(ctx, obj.ID, "critique", answer, as("alice")); !errors.Is(err, run.ErrNoAction) {
		t.Fatalf("pressed twice: %v", err)
	}
}

// Without names of people the conversation is called by its first message until the model names it, and the
// object by the model; what people call them stays.
func TestNames(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := builderPackage()
	in := p.Scenarios["intake"]
	in.OutputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["reply"],"properties":{"reply":{"type":"string"},"state_ops":{"type":"array"}}}`)
	p.Scenarios["intake"] = in
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Outputs: []string{
		`{"reply":"Tell me more","_charter_title":null,"_charter_object_title":null}`,
		`{"reply":"I see","_charter_title":" Assigning\n tasks ","_charter_object_title":"Task assigner"}`,
		`{"reply":"More"}`,
		`{"reply":"Hi","_charter_title":"Greeting","_charter_object_title":"Another"}`,
	}}
	eng, _, _, _ := startEngine(t, pool, model)
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	open := func() string {
		c, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	conv := open()
	say := func(conv, text string) {
		t.Helper()
		id, _, _, err := eng.Say(ctx, obj.ID, conv, uuid.NewString(), "alice", nil, text, run.Attachments{})
		if err != nil {
			t.Fatal(err)
		}
		if s := waitDone(t, pool, id); s != run.StatusOK {
			t.Fatalf("%s %s", s, runError(t, pool, id))
		}
	}
	names := func(conv string) [2]string {
		v, err := eng.GetObject(ctx, obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(v.Conversations, func(c run.ConversationView) bool { return c.ID == conv })
		return [2]string{v.Title, v.Conversations[i].Title}
	}
	say(conv, "Hey, I need an agent\nthat assigns tasks")
	if got := names(conv); got != [2]string{"", "Hey, I need an agent"} {
		t.Fatalf("nothing is clear yet: %q", got)
	}
	say(conv, "it takes new tasks")
	if got := names(conv); got != [2]string{"Task assigner", "Assigning tasks"} {
		t.Fatalf("named: %q", got)
	}
	say(conv, "and more")
	if s := string(model.Schemas[2]); strings.Contains(s, "_charter_") || !strings.Contains(string(model.Schemas[1]), run.TitleField) {
		t.Fatalf("named once: %s", s)
	}
	theirs := open()
	title := "By hand"
	if _, err := eng.UpdateConversation(ctx, obj.ID, theirs, &title, nil, "alice"); err != nil {
		t.Fatal(err)
	}
	say(theirs, "hello")
	if got := names(theirs); got != [2]string{"Task assigner", "By hand"} {
		t.Fatalf("names of people stay: %q", got)
	}
	types := []string{}
	for _, e := range events(t, eng, obj.ID) {
		if e.Type == "object" {
			types = append(types, string(e.Data))
		}
	}
	if len(types) != 2 || !strings.Contains(types[1], "Task assigner") {
		t.Fatalf("the stream tells the name: %v", types)
	}
}

// A talk with an agent is named the same way.
func TestTalkName(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	talkAgent(t, pool)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"reply":"Fine","_charter_title":"Weekly report"}`}})
	id, r, _, _, err := eng.StartTalk(ctx, access.ForAccount(people["alice"]), "alert-triage", talker("alice"), "m1", "hey, what about the report")
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, r); s != run.StatusOK {
		t.Fatalf("%s %s", s, runError(t, pool, r))
	}
	if v, err := eng.Talk(ctx, people["alice"], id); err != nil || v.Title != "Weekly report" {
		t.Fatalf("%q %v", v.Title, err)
	}
}

// An evaluation says what would start and starts nothing: the case tells how the actions are.
func TestEvaluateStarts(t *testing.T) {
	model := &stub.Model{Outputs: []string{`{"reply":"x","_charter_start":["critique"]}`, `{"reply":"x","_charter_start":["critique"]}`,
		`{"reply":"x","_charter_start":["critique"]}`, `{"reply":"it runs already","_charter_start":[]}`}}
	drv, _, _, _ := stub.Set(model)
	eng, err := run.New(newDB(t), drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scn := startsPackage().Scenarios["intake"]
	eval := func(input string) run.EvalResult {
		res, err := eng.Evaluate(tenant.Background(), "a", scn, nil, nil, json.RawMessage(input), run.EvalOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := eval(`{"object":{"actions":[{"scenario":"critique","label":"Critic"}]}}`); res.Problem != "" || !reflect.DeepEqual(res.Starts, []string{"critique"}) || res.Attempts != 1 {
		t.Fatalf("%+v", res)
	}
	if res := eval(`{"object":{"actions":[{"scenario":"critique","label":"Critic","running":true}]}}`); res.Problem != "" || len(res.Starts) != 0 || res.Attempts != 3 {
		t.Fatalf("%+v", res)
	}
	if ps := schema.Check(model.Schemas[0], json.RawMessage(`{"reply":"x","_charter_start":["other"]}`)); len(ps) == 0 {
		t.Fatal("the schema takes any id")
	}
}

// A conversation with built-in functions alone: a tool the model made up is an answer to the model, whatever
// tools the installation has, and the run goes on.
func TestMadeUpTool(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	p := publishPackage()
	intake := p.Scenarios["intake"]
	intake.Tools, intake.MaxToolCalls = []string{run.BuiltinConnect}, 5
	p.Scenarios["intake"] = intake
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{ToolCalls: [][]stub.ToolCall{{{Tool: "charter.start", Args: `{}`}}}, Outputs: []string{`{"reply":"ok"}`}}
	eng := startPublisherWith(t, pool, model)
	obj := draftWith(t, eng, "alice", exampleFiles(t, "ticket-triage", nil))
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "check it", run.Attachments{Account: people["alice"]})
	if err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Fatalf("%s %s", s, runError(t, pool, id))
	}
	if got := model.ToolResults[0][0]; !strings.Contains(got, "there is no tool charter.start") {
		t.Fatalf("the model hears: %s", got)
	}
}
