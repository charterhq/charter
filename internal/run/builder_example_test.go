package run_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/schema"
	"github.com/charterhq/charter/internal/tenant"
)

// How short an answer is, the instructions say. The schema stops only one out of all measure: a refused answer
// loses the work that came with it, the files of a package too.
func TestBuilderKeepsWorkOfALongReply(t *testing.T) {
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatal(problems)
	}
	for _, name := range []string{"intake", "understand", "critique", "describe", "conform", "integrate"} {
		sc := p.Scenarios[name]
		if sc == nil {
			t.Fatalf("no scenario %s", name)
		}
		for length, fits := range map[int]bool{1500: true, 5000: false} {
			answer, _ := json.Marshal(map[string]any{"reply": strings.Repeat("a", length), "state_ops": []any{}})
			if found := schema.Check(sc.OutputSchema, answer); (len(found) == 0) != fits {
				t.Errorf("%s: a reply of %d characters: %v", name, length, found)
			}
		}
	}
}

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
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: m.Name, Team: m.Team},
		m.Version, "local", stored); err != nil {
		t.Fatal(err)
	}
	model := &stub.Model{Outputs: []string{`{"reply":"Got it: the agent sorts incoming tickets. What starts it?","state_ops":[
		{"op":"set","field":"work","value":"Sorts incoming support tickets by category; today a person does it by hand."}],"_charter_start":[]}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()

	obj, err := eng.CreateObject(ctx, "builder", "platform", "Ticket sorting", nil, as("alice"))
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
		"inputs":   edit(`[{"id":"i1","what":"a new ticket","launch":"pager"},{"id":"i2","what":"a chat question","launch":"message","receiver":"fax"}]`),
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
	for _, v := range got.Views {
		if v.ID != "readiness" && v.ID != "design" {
			continue
		}
		want := map[string]string{"readiness": "the design is not reviewed yet", "design": "launch pager is not in this installation (counted from the catalog)"}[v.ID]
		if !strings.Contains(v.Text, want) {
			t.Errorf("view %s lacks %q:\n%s", v.ID, want, v.Text)
		}
	}
	// the checks of building the package and of publishing it render: they say what is missing, not a template error
	for _, a := range got.Actions {
		for _, p := range a.Problems {
			if strings.HasPrefix(p, "checks:") {
				t.Errorf("checks of %s: %s", a.Scenario, p)
			}
		}
		if a.Scenario == "critique" && slices.Contains(a.Problems, "the design is not reviewed yet") {
			t.Errorf("the review waits for itself: %q", a.Problems)
		}
		if a.Scenario == "describe" || a.Scenario == "critique" {
			// the gaps the catalog shows and the empty sections of the brief are counted by code, and hold the
			// review already: the person learns of them before it
			for _, want := range []string{"input i1: launch pager is not in this installation",
				"input i2: receiver fax of message is not in this installation", "the brief section trigger is empty and no open question says why"} {
				if !slices.Contains(a.Problems, want) {
					t.Errorf("describe problems lack %q: %q", want, a.Problems)
				}
			}
		}
	}
	for _, tr := range got.Transitions {
		for _, p := range tr.Problems {
			if strings.HasPrefix(p, "checks:") {
				t.Errorf("checks of the transition to %s: %s", tr.To, p)
			}
		}
	}
	// the draft a publication takes: the package and the integration the integration step wrote, together
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{
		"package":     {Value: json.RawMessage(`[{"id":"f1","path":"agent.yml","content":"a"}]`), Rev: got.Rev},
		"integration": {Value: json.RawMessage(`[{"id":"i1","path":"integrations/crm/integration.yml","content":"b"},{"id":"i2","path":"scripts/list_deals.py","content":"c"}]`), Rev: got.Rev},
	}, "alice"); err != nil {
		t.Fatal(err)
	}
	d, err := eng.DraftPackage(ctx, obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range d.Files {
		paths = append(paths, f.Path)
	}
	if strings.Join(paths, ",") != "agent.yml,integrations/crm/integration.yml,scripts/list_deals.py" {
		t.Fatalf("the draft: %v", paths)
	}
}

// A draft is published with its integration and without one: most agents have none.
func TestBuilderPublishParams(t *testing.T) {
	text, err := os.ReadFile("../../examples/builder/object/publish-params.json.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	file := func(path string) map[string]any { return map[string]any{"path": path, "content": "x"} }
	for _, c := range []struct {
		name  string
		state map[string]any
		want  string
	}{
		{"no integration", map[string]any{"package": []any{file("agent.yml")}}, "agent.yml"},
		{"with one", map[string]any{"package": []any{file("agent.yml")}, "integration": []any{file("tools/a.py")}}, "agent.yml tools/a.py"},
	} {
		raw, err := object.Params("publish", string(text), object.ParamsData{State: c.state})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got struct {
			Files []struct{ Path string } `json:"files"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, f := range got.Files {
			paths = append(paths, f.Path)
		}
		if strings.Join(paths, " ") != c.want {
			t.Errorf("%s: %v, want %s", c.name, paths, c.want)
		}
	}
}

// What holds the publication and what is only told, by the state of the draft: nothing but a serious remark,
// or work that is not done, keeps the button closed.
func TestBuilderNextStage(t *testing.T) {
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatal(problems)
	}
	files := []any{map[string]any{"id": "f1", "path": "agent.yml"}}
	remark := func(priority, status string) map[string]any {
		return map[string]any{"id": "p1", "priority": priority, "status": status, "text": "the text", "effect": "a refund goes out by itself"}
	}
	type d = object.ParamsData
	for name, c := range map[string]struct {
		data         d
		holds, notes string
	}{
		"nothing yet":       {d{State: map[string]any{}, Ran: map[string]int64{}, Stale: map[string]bool{}}, "the agent is not prepared yet", ""},
		"not checked":       {d{State: map[string]any{"package": files}, Ran: map[string]int64{"describe": 5}, Stale: map[string]bool{}}, "the agent changed after it was prepared", ""},
		"checked before":    {d{State: map[string]any{"package": files}, Ran: map[string]int64{"describe": 5, "conform": 4}, Stale: map[string]bool{}}, "the agent changed after it was prepared", ""},
		"the brief changed": {d{State: map[string]any{"package": files}, Ran: map[string]int64{"describe": 5, "conform": 6}, Stale: map[string]bool{"describe": true}}, "the agent changed after it was prepared", ""},
		"a gap": {d{State: map[string]any{"package": files, "package_remarks": []any{remark("gap", "open")}}, Ran: map[string]int64{"describe": 5, "conform": 6}, Stale: map[string]bool{}},
			"not right yet: a refund goes out by itself", ""},
		"a gap with nothing said": {d{State: map[string]any{"package": files, "package_remarks": []any{map[string]any{"id": "p1", "priority": "gap", "status": "open", "effect": " "}}}, Ran: map[string]int64{"describe": 5, "conform": 6}, Stale: map[string]bool{}},
			"not right yet:", ""},
		"a doubt": {d{State: map[string]any{"package": files, "package_remarks": []any{remark("doubt", "open")}}, Ran: map[string]int64{"describe": 5, "conform": 6}, Stale: map[string]bool{}},
			"", "the text"},
		"closed":    {d{State: map[string]any{"package": files, "package_remarks": []any{remark("gap", "closed")}}, Ran: map[string]int64{"describe": 5, "conform": 5}, Stale: map[string]bool{}}, "", ""},
		"published": {d{Base: map[string]any{"agent": "a"}, State: map[string]any{"package_remarks": []any{remark("gap", "open")}}, Ran: map[string]int64{}, Stale: map[string]bool{}}, "", ""},
	} {
		for what, x := range map[string]struct{ text, want string }{"holds": {p.TransitionChecks["published"], c.holds}, "notes": {p.TransitionNotes["published"], c.notes}} {
			got, err := object.RenderView(what, x.text, c.data)
			if err != nil || strings.TrimSpace(got) != x.want {
				t.Errorf("%s: %s %q, want %q: %v", name, what, strings.TrimSpace(got), x.want, err)
			}
		}
	}
}

// The review stops the preparation only with what the person alone can decide: a default told on the card stops
// nothing, but no default decides what the agent may do or which data it reads.
func TestBuilderReviewStops(t *testing.T) {
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatal(problems)
	}
	state := func(remark map[string]any) map[string]any {
		s := map[string]any{"need": "needed", "decision": "d", "data_class": "internal", "questions": "q", "inputs": []any{map[string]any{"id": "i1", "origin": "o"}},
			"outcomes": []any{map[string]any{"id": "o1", "kind": "unknown"}}}
		if remark != nil {
			s["remarks"] = []any{remark}
		}
		return s
	}
	remark := func(over map[string]any) map[string]any {
		r := map[string]any{"id": "r1", "priority": "gap", "status": "open", "to": "person", "about": "quality", "text": "t"}
		for k, v := range over {
			r[k] = v
		}
		return r
	}
	for name, c := range map[string]struct {
		remark map[string]any
		stops  bool
		note   string
	}{
		"no remarks":                {nil, false, ""},
		"only the person knows":     {remark(nil), true, ""},
		"a default":                 {remark(map[string]any{"assume": "the author owns it"}), false, "taken until you say otherwise: the author owns it"},
		"a default on an action":    {remark(map[string]any{"assume": "it acts by itself", "about": "actions"}), true, "taken until you say otherwise: it acts by itself"},
		"a default on the data":     {remark(map[string]any{"assume": "internal", "about": "data_class"}), true, "taken until you say otherwise: internal"},
		"a default on the need":     {remark(map[string]any{"assume": "stays an agent", "about": "need"}), true, "taken until you say otherwise: stays an agent"},
		"for those who run Charter": {remark(map[string]any{"to": "platform"}), false, ""},
		"answered":                  {remark(map[string]any{"status": "closed", "assume": "x"}), false, ""},
		"a doubt":                   {remark(map[string]any{"priority": "doubt"}), false, ""},
	} {
		d := object.ParamsData{State: state(c.remark), Ran: map[string]int64{"critique": 1}, Stale: map[string]bool{}, Catalog: map[string]any{}}
		got, err := object.RenderView("describe", p.Scenarios["describe"].ObjectChecks, d)
		if err != nil || strings.Contains(got, "the review has questions to you") != c.stops {
			t.Errorf("%s: %q, stops %v: %v", name, strings.TrimSpace(got), c.stops, err)
		}
		if notes, err := object.RenderView("notes", p.TransitionNotes["published"], d); err != nil || strings.TrimSpace(notes) != c.note {
			t.Errorf("%s: note %q, want %q: %v", name, strings.TrimSpace(notes), c.note, err)
		}
		// what stops is what the card asks, and nothing else is
		if qs := builderQuestions(t, p, d); (len(qs) == 1) != c.stops {
			t.Errorf("%s: questions %+v, stops %v", name, qs, c.stops)
		}
	}
	// the class of the data is asked by code: a model overlooks it, and the package would take "internal" in silence
	for _, name := range []string{"critique", "describe"} {
		for _, class := range []string{"", "personal"} {
			st := state(nil)
			st["data_class"] = class
			d := object.ParamsData{State: st, Ran: map[string]int64{"critique": 1}, Stale: map[string]bool{}, Catalog: map[string]any{"data_classes": []any{"personal"}}}
			got, err := object.RenderView(name, p.Scenarios[name].ObjectChecks, d)
			if err != nil || strings.Contains(got, "the data class is not picked") != (class == "") {
				t.Errorf("%s with class %q: %q %v", name, class, strings.TrimSpace(got), err)
			}
		}
	}
}

type builderQuestion struct {
	ID, Text, Hint, About, Answer string
	Own                           *bool
	Options                       []struct {
		Label     string
		Suggested bool
		Set       map[string]any
	}
	Write struct {
		Field, ID, Answer string
		Set               map[string]any
	}
}

func builderQuestions(t *testing.T, p *pkg.Package, d object.ParamsData) []builderQuestion {
	t.Helper()
	text, err := object.RenderView("questions", p.TransitionQuestions["published"], d)
	if err == nil {
		err = run.CheckQuestions(text)
	}
	var qs []builderQuestion
	if err == nil {
		err = json.Unmarshal([]byte(text), &qs)
	}
	if err != nil {
		t.Fatalf("%v:\n%s", err, text)
	}
	return qs
}

// The questions of the review on the card: the words of the critic for the person, the class of the data and
// the need as choices that settle their field, an answered one with its answer.
func TestBuilderQuestions(t *testing.T) {
	p, problems := pkg.Load(os.DirFS("../../examples/builder"))
	if problems != nil {
		t.Fatal(problems)
	}
	gap := func(id string, over map[string]any) any {
		r := map[string]any{"id": id, "priority": "gap", "status": "open", "to": "person", "about": "audience", "text": "for the builder"}
		for k, v := range over {
			r[k] = v
		}
		return r
	}
	classes := map[string]any{"data_classes": []any{"public", "internal", "confidential", "personal"}}
	d := object.ParamsData{Catalog: classes, State: map[string]any{"remarks": []any{
		gap("r1", map[string]any{"ask": "Say \"hello\"\nin which language?", "why": "the author reads it", "options": []any{map[string]any{"label": "The ticket's", "suggested": true}, map[string]any{"label": "English"}}}),
		gap("r2", nil),
		gap("r3", map[string]any{"about": "data_class", "ask": "May a ticket hold names?"}),
		gap("r4", map[string]any{"about": "data_class", "ask": "And phones?"}),
		gap("r5", map[string]any{"about": "need", "ask": "A rule does it. Build it still?"}),
		gap("r6", map[string]any{"status": "closed", "ask": "Who reads it?", "answer": "the \"on-call\" engineer"}),
		gap("r7", map[string]any{"status": "closed"}),
	}}}
	qs := builderQuestions(t, p, d)
	if len(qs) != 6 {
		t.Fatalf("%d questions: %+v", len(qs), qs)
	}
	if q := qs[0]; q.Text != "Say \"hello\"\nin which language?" || q.Hint != "the author reads it" || len(q.Options) != 2 || !q.Options[0].Suggested || q.About != "audience" ||
		q.Write.Field != "remarks" || q.Write.ID != "r1" || q.Write.Answer != "answer" || q.Write.Set["status"] != "closed" {
		t.Errorf("the critic's: %+v", q)
	}
	if qs[1].Text != "for the builder" {
		t.Errorf("a remark of an earlier version: %+v", qs[1])
	}
	set := []any{}
	for _, o := range qs[2].Options {
		set = append(set, o.Set["data_class"])
	}
	if !slices.Equal(set, []any{"internal", "personal", "confidential", "public"}) || qs[2].Own == nil || *qs[2].Own {
		t.Errorf("the class: %v %+v", set, qs[2])
	}
	if qs[3].Text != "And phones?" || len(qs[3].Options) != 0 {
		t.Errorf("the class is asked once: %+v", qs[3])
	}
	if o := qs[4].Options; len(o) != 2 || o[0].Set != nil || o[1].Set["need"] != "not_needed" {
		t.Errorf("the need: %+v", o)
	}
	if qs[5].Answer != "the \"on-call\" engineer" {
		t.Errorf("answered: %+v", qs[5])
	}
	// what this installation cannot take is not offered, own words are taken instead
	d.Catalog = map[string]any{"data_classes": []any{"internal"}}
	if q := builderQuestions(t, p, d)[2]; len(q.Options) != 1 || !*q.Own {
		t.Errorf("one class: %+v", q)
	}
	d.Base = map[string]any{"agent": "a"}
	if qs := builderQuestions(t, p, d); len(qs) != 0 {
		t.Errorf("a published agent: %+v", qs)
	}
}
