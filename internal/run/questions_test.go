package run_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// askingPackage is preparePackage whose preparation asks: a case with ask holds the building until it is
// answered; the question about the notes has only its options, and one of them settles the notes too.
func askingPackage() run.Package {
	p := preparePackage()
	p.Object.Schema = strings.Replace(p.Object.Schema, `"came":{"type":"string"}`, `"came":{"type":"string"},"ask":{"type":"string"},"answer":{"type":"string"},"state":{"type":"string"}`, 1)
	holds := `{{range .state.cases}}{{if and .ask (not .answer)}}a question is open{{"\n"}}{{end}}{{end}}`
	for i := range p.Object.Actions {
		if p.Object.Actions[i].Scenario == "build" {
			p.Object.Actions[i].Checks += holds
			p.Object.Actions[i].Reads = []string{"work", "cases"}
		}
	}
	p.Object.Transitions[0].Prepare.Questions = `[{{$sep := ""}}{{range .state.cases}}{{if .ask}}{{$sep}}{{$sep = ","}}
		{"id": {{json .id}}, "text": {{json .ask}}, "hint": "it changes the work", "about": "work", "answer": {{json (or .answer "")}},
		 "own": {{if eq .id "c2"}}false{{else}}true{{end}},
		 "options": [{"label": "Yes", "suggested": true}, {"label": "No", "set": {"notes": "said no"}}],
		 "write": {"field": "cases", "id": {{json .id}}, "answer": "answer", "set": {"state": "closed"}}}{{end}}{{end}}]`
	return p
}

type asking struct {
	eng  *run.Engine
	view func() run.ObjectView
	ran  func(string) []string
	pool *pgxpool.Pool
}

// askingBench is an object with two open questions, c1 and c2.
func askingBench(t *testing.T, outputs ...string) asking {
	eng, view, ran, pool := prepareBench(t, &stub.Model{Outputs: outputs})
	applyPackage(t, pool, "1.1.0", askingPackage())
	v := view()
	if _, err := eng.EditState(tenant.Background(), v.ID, map[string]run.FieldEdit{"cases": {Rev: v.Rev,
		Value: []byte(`[{"id":"c1","came":"disk","ask":"Is it urgent?"},{"id":"c2","came":"cpu","ask":"Does it page?"}]`)}}, "alice"); err != nil {
		t.Fatal(err)
	}
	return asking{eng, view, ran, pool}
}

func (a asking) answer(rev int64, who string, answers map[string]run.Answer) (run.Answered, error) {
	return a.eng.AnswerQuestions(tenant.Background(), a.view().ID, "review", rev, answers, as(who))
}

// The answers are the words of the person, the ones left hold the preparation, and the last one goes on with it.
func TestAnswerQuestions(t *testing.T) {
	a := askingBench(t, says("trigger", "built"), says("notes", "fine"))
	v := a.view()
	qs := v.Transitions[0].Questions
	if len(qs) != 2 || qs[0].Text != "Is it urgent?" || !qs[0].Own || qs[1].Own || qs[0].About != "work" || len(qs[0].Options) != 2 || !qs[0].Options[0].Suggested {
		t.Fatalf("questions: %+v", qs)
	}
	if v.Transitions[0].Prepare.Questions != "" {
		t.Error("the snapshot shows the template")
	}
	out, err := a.answer(v.Rev, "alice", map[string]run.Answer{"c1": {Text: "  only at night, key AKIA" + strings.Repeat("Q7x", 8) + " "}})
	if err != nil || out.Left != 1 || out.Preparation != nil || out.Refused != "" {
		t.Fatalf("one of two: %+v %v", out, err)
	}
	now := a.view()
	c1 := now.State["cases"].([]any)[0].(map[string]any)
	if got := c1["answer"].(string); !strings.HasPrefix(got, "only at night, key ") || strings.Contains(got, "Q7xQ7x") || c1["state"] != "closed" || c1["came"] != "disk" {
		t.Fatalf("the case: %+v", c1)
	}
	if s := now.Sources["cases/c1"]; s.Source != "person" || s.By != "alice" {
		t.Errorf("source: %+v", s)
	}
	if qs := now.Transitions[0].Questions; qs[0].Answer == "" || qs[1].Answer != "" {
		t.Errorf("after one answer: %+v", qs)
	}
	// the revision seen before the first answer is good for the second: nobody touched that question
	out, err = a.answer(v.Rev, "alice", map[string]run.Answer{"c2": {Option: "No"}})
	if err != nil || out.Left != 0 || out.Preparation == nil || out.Preparation.State != run.PrepareRunning || out.Preparation.By != "alice" {
		t.Fatalf("the last one: %+v %v", out, err)
	}
	end := prepareEnd(t, a.view)
	if end.Preparation.State != run.PrepareReady {
		t.Fatalf("%+v", end.Preparation)
	}
	ranAre(t, "steps", a.ran("ok"), "build", "check")
	var details string
	if err := a.pool.QueryRow(tenant.Background(), `SELECT string_agg(details::text, ' ' ORDER BY id) FROM audit_log WHERE target = $1 AND action = 'object.answer' AND actor_kind = 'person'`, v.ID).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, `"c1"`) || !strings.Contains(details, `"c2"`) || strings.Contains(details, "night") {
		t.Errorf("audit: %s", details)
	}
}

// An option settles the fields the package names for it.
func TestAnswerSetsFields(t *testing.T) {
	a := askingBench(t)
	if _, err := a.answer(a.view().Rev, "alice", map[string]run.Answer{"c2": {Option: "No"}}); err != nil {
		t.Fatal(err)
	}
	if v := a.view(); v.State["notes"] != "said no" || v.Sources["notes"].By != "alice" {
		t.Fatalf("notes: %v %+v", v.State["notes"], v.Sources["notes"])
	}
}

func TestAnswerRefused(t *testing.T) {
	a := askingBench(t)
	v := a.view()
	for name, c := range map[string]struct {
		id     string
		answer run.Answer
	}{
		"nothing":      {"c1", run.Answer{Text: "  "}},
		"both":         {"c1", run.Answer{Text: "x", Option: "Yes"}},
		"no option":    {"c1", run.Answer{Option: "Maybe"}},
		"own words":    {"c2", run.Answer{Text: "sometimes"}},
		"far too long": {"c1", run.Answer{Text: strings.Repeat("я", 2001)}},
	} {
		var invalid *run.InvalidError
		if _, err := a.answer(v.Rev, "alice", map[string]run.Answer{c.id: c.answer}); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := a.answer(v.Rev, "bob", map[string]run.Answer{"c1": {Option: "Yes"}}); !errors.Is(err, run.ErrNoRole) {
		t.Errorf("without a role: %v", err)
	}
	if _, err := a.answer(v.Rev, "nobody", map[string]run.Answer{"c1": {Option: "Yes"}}); !errors.Is(err, run.ErrNoRole) {
		t.Errorf("without an account: %v", err)
	}
	if got := a.view(); got.Rev != v.Rev {
		t.Fatalf("a refusal wrote: revision %d, was %d", got.Rev, v.Rev)
	}
}

// What was answered in another tab, or changed in the conversation, is not written over: all or nothing.
func TestAnswerClosedQuestion(t *testing.T) {
	a := askingBench(t)
	v := a.view()
	if _, err := a.answer(v.Rev, "alice", map[string]run.Answer{"c1": {Option: "Yes"}}); err != nil {
		t.Fatal(err)
	}
	var closed *run.QuestionClosedError
	_, err := a.answer(v.Rev, "alice", map[string]run.Answer{"c1": {Option: "No"}, "c2": {Option: "Yes"}})
	if !errors.As(err, &closed) || closed.ID != "c1" || len(closed.Questions) != 2 || closed.Questions[1].Answer != "" {
		t.Fatalf("the second tab: %+v %v", closed, err)
	}
	if qs := a.view().Transitions[0].Questions; qs[0].Answer != "Yes" || qs[1].Answer != "" {
		t.Fatalf("after it: %+v", qs)
	}
	// a field an option settles changed meanwhile
	edit(t, a.eng, a.view(), "notes", "by hand")
	if _, err := a.answer(v.Rev, "alice", map[string]run.Answer{"c2": {Option: "No"}}); !errors.As(err, &closed) {
		t.Fatalf("over a newer field: %v", err)
	}
	if _, err := a.answer(v.Rev, "alice", map[string]run.Answer{"c2": {Option: "Yes"}}); err != nil {
		t.Fatalf("an option that touches nothing else: %v", err)
	}
}

// The answers stay when the preparation cannot go on; what holds it besides the questions is told in their place.
func TestAnswersStay(t *testing.T) {
	both := map[string]run.Answer{"c1": {Option: "Yes"}, "c2": {Option: "Yes"}}
	t.Run("refused", func(t *testing.T) {
		a := askingBench(t)
		p := askingPackage()
		c := p.Connections["platform"]
		c.Scenarios = slices.DeleteFunc(slices.Clone(c.Scenarios), func(s string) bool { return s == "build" })
		p.Connections["platform"] = c
		applyPackage(t, a.pool, "1.2.0", p)
		out, err := a.answer(a.view().Rev, "alice", both)
		if err != nil || out.Refused == "" || out.Preparation != nil {
			t.Fatalf("%+v %v", out, err)
		}
		if qs := a.view().Transitions[0].Questions; qs[0].Answer != "Yes" || qs[1].Answer != "Yes" {
			t.Fatalf("the answers: %+v", qs)
		}
	})
	t.Run("held by something else", func(t *testing.T) {
		a := askingBench(t)
		p := askingPackage()
		for i := range p.Object.Actions {
			if p.Object.Actions[i].Scenario == "build" {
				p.Object.Actions[i].Checks += "no owner is named"
			}
		}
		applyPackage(t, a.pool, "1.2.0", p)
		out, err := a.answer(a.view().Rev, "alice", both)
		if err != nil || out.Preparation == nil || out.Preparation.State != run.PrepareBlocked {
			t.Fatalf("%+v %v", out, err)
		}
		v := a.view()
		if v.Preparation == nil || v.Preparation.Rev != v.Rev || !slices.Equal(v.Preparation.Problems, []string{"no owner is named"}) {
			t.Fatalf("%+v at %d", v.Preparation, v.Rev)
		}
	})
}

// A template that writes no list of questions hides them, the rest of the object is read as before.
func TestQuestionsBroken(t *testing.T) {
	a := askingBench(t)
	for i, text := range []string{`[{"id": "c1"`, `[{"id": "c1", "text": "", "write": {"field": "work"}}]`, `{{index .state.cases 7}}`} {
		p := askingPackage()
		p.Object.Transitions[0].Prepare.Questions = text
		applyPackage(t, a.pool, "2."+string(rune('0'+i))+".0", p)
		if v := a.view(); len(v.Transitions[0].Questions) != 0 || len(v.Transitions[0].Problems) == 0 {
			t.Errorf("%s: %+v", text, v.Transitions[0])
		}
	}
}
