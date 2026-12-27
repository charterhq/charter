package run

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// plan reads "a! b:ask c<a,b" : ! – important, :ask, < – needs; a state after = ("a=done", "a=skipped/condition").
func plan(s string) []PlanStep {
	var out []PlanStep
	for _, w := range strings.Fields(s) {
		st := PlanStep{State: StepPlanned}
		if v, state, ok := strings.Cut(w, "="); ok {
			name, reason, _ := strings.Cut(state, "/")
			w, st.State, st.Reason = v, StepState(name), reason
		}
		if v, needs, ok := strings.Cut(w, "<"); ok {
			w, st.Needs = v, strings.Split(needs, ",")
		}
		w, st.Ask = strings.CutSuffix(w, ":ask")
		st.ID, st.Important = strings.CutSuffix(w, "!")
		out = append(out, st)
	}
	return out
}

func states(steps []PlanStep) string {
	var out []string
	for _, s := range steps {
		w := s.ID + "=" + string(s.State)
		if s.Reason != "" {
			w += "/" + s.Reason
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

func TestNext(t *testing.T) {
	for _, c := range []struct {
		name, steps, want string
		move              PlanMove
		step              int
		stopped           bool
	}{
		{"the first goes", "a b:ask", "a=planned b=planned", MoveSend, 0, false},
		{"the rest asks at once", "a=done b:ask c", "a=done b=waiting c=waiting", MoveAsk, 1, false},
		{"an open question", "a=done b:ask=waiting c=waiting", "a=done b=waiting c=waiting", MoveWait, 1, false},
		{"a failure keeps nobody back", "a=refused b", "a=refused b=planned", MoveSend, 1, false},
		{"an important one does", "a!=unknown b c", "a=unknown b=not_run/important c=not_run/important", MoveFinish, -1, false},
		{"an important one left out does not", "a!=skipped/condition b", "a=skipped/condition b=planned", MoveSend, 1, false},
		{"a chain of needs", "a=refused b<a c<b d", "a=refused b=skipped/needs c=skipped/needs d=planned", MoveSend, 3, false},
		{"a chain of conditions", "a=skipped/condition b<a c<b", "a=skipped/condition b=skipped/condition c=skipped/condition", MoveFinish, -1, false},
		{"not done is more than left out", "a=skipped/condition b=refused c<a,b", "a=skipped/condition b=refused c=skipped/needs", MoveFinish, -1, false},
		{"an important one skipped for its need", "a=refused b!<a c", "a=refused b=skipped/needs c=not_run/important", MoveFinish, -1, false},
		{"nobody is left to ask", "a=refused b:ask<a", "a=refused b=skipped/needs", MoveFinish, -1, false},
		{"stopped", "a=done b:ask=waiting c", "a=done b=not_run/stopped c=not_run/stopped", MoveFinish, -1, true},
		{"its system was taken back while it waited", "a=done b!=refused c=waiting", "a=done b=refused c=not_run/important", MoveFinish, -1, false},
		{"nothing to do", "", "", MoveFinish, -1, false},
	} {
		steps := plan(c.steps)
		move, i := Next(steps, c.stopped)
		if got := states(steps); got != c.want || move != c.move || i != c.step {
			t.Errorf("%s: %s %d, %s", c.name, move, i, got)
		}
	}
}

func TestAnswer(t *testing.T) {
	const open = "a=done b!:ask=waiting c=waiting d<c=waiting"
	for _, c := range []struct{ name, steps, ticked, want string }{
		{"all", open, "b c d", "a=done b=planned c=planned d=planned"},
		{"one without the step it needs", open, "b d", ""},
		{"one that stands on it goes too", open, "b", "a=done b=planned c=declined/person d=declined/needs"},
		{"the important one takes the rest", "b!=waiting c=waiting", "c", ""},
		{"nothing is a no", open, "", "a=done b=rejected c=rejected d=rejected"},
		{"a step that is not asked about", open, "a b", ""},
		{"a step nobody knows", open, "b x", ""},
	} {
		steps := plan(c.steps)
		got, ok := Agree(steps, strings.Fields(c.ticked))
		if ok != (c.want != "") || ok && states(got) != c.want {
			t.Errorf("%s: %v %s", c.name, ok, states(got))
		}
		if states(steps) != states(plan(c.steps)) {
			t.Errorf("%s: the steps given were changed", c.name)
		}
	}
	got := Preview(plan("b!=waiting c=waiting d=waiting"), []string{"c", "d"})
	if states(got) != "b=declined/person c=declined/important d=declined/important" || got[1].Detail != "b" {
		t.Errorf("preview: %s, because of %q", states(got), got[1].Detail)
	}
}

func TestEndOf(t *testing.T) {
	for _, c := range []struct {
		steps string
		stop  PlanStop
		want  PlanEnd
	}{
		{"", NotStopped, PlanEnd{Status: StatusOK}},
		{"a=done b=done", NotStopped, PlanEnd{StatusOK, 2, 2, false}},
		{"a=done b=refused", NotStopped, PlanEnd{StatusPartial, 1, 2, false}},
		{"a=unknown b=skipped/needs", NotStopped, PlanEnd{StatusFailed, 0, 2, true}},
		{"a=skipped/condition", NotStopped, PlanEnd{Status: StatusOK}},
		{"a=done b=declined/person", NotStopped, PlanEnd{StatusOK, 1, 1, false}},
		{"a=done b=rejected", NotStopped, PlanEnd{StatusCancelled, 1, 2, false}},
		{"a=not_run/shadow b=not_run/shadow", NotStopped, PlanEnd{Status: StatusOK}},
		{"a=done b=not_run/stopped", StoppedByUser, PlanEnd{StatusCancelled, 1, 2, true}},
		{"a=done b=rejected", StoppedAgent, PlanEnd{StatusSuspended, 1, 2, true}},
	} {
		if got := EndOf(plan(c.steps), c.stop); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.steps, got, c.want)
		}
	}
}

// Whatever the plan, the failures and the answer, the promises to people hold: one question, nothing unticked goes,
// nothing goes past a step it needs or an important one, and a failure keeps back only those.
func TestPlanPromises(t *testing.T) {
	for n := 1; n <= 3; n++ {
		per := make([]int, n) // important, ask, left out, fails, unticked, needs of the steps before
		total := 1
		for i := range per {
			per[i] = 32 << i
			total *= per[i]
		}
		// all plans of up to two steps, a sample of three
		runs, every := total, n < 3
		if !every {
			runs = 300_000
		}
		rnd := rand.New(rand.NewSource(1))
		for k := range runs {
			x := k
			if !every {
				x = rnd.Intn(total)
			}
			walk(t, per, x)
			if t.Failed() {
				return
			}
		}
	}
	rnd, per := rand.New(rand.NewSource(2)), []int{32, 64, 128, 256, 512}
	for range 200_000 {
		if walk(t, per, rnd.Intn(32*64*128*256*512)); t.Failed() {
			return
		}
	}
}

func walk(t *testing.T, per []int, code int) {
	t.Helper()
	steps := make([]PlanStep, len(per))
	fails, off := map[int]bool{}, map[string]bool{}
	say := ""
	for i := range per {
		b := code % per[i]
		code /= per[i]
		s := PlanStep{ID: fmt.Sprint("s", i), State: StepPlanned, Important: b&1 > 0, Ask: b&2 > 0}
		if b&4 > 0 {
			s.State, s.Reason = StepSkipped, WhyCondition
		}
		fails[i], off[s.ID] = b&8 > 0, b&16 > 0
		for j := range i {
			if b>>(5+j)&1 > 0 {
				s.Needs = append(s.Needs, fmt.Sprint("s", j))
			}
		}
		steps[i] = s
		say += fmt.Sprintf("%+v fails=%v off=%v; ", s, fails[i], off[s.ID])
	}
	var sent []int
	asked := map[string]bool{}
	for turn := 0; ; turn++ {
		if turn > 20 {
			t.Fatalf("no end: %s", say)
		}
		move, i := Next(steps, false)
		if move == MoveFinish {
			break
		}
		switch move {
		case MoveSend:
			sent = append(sent, i)
			if steps[i].State = StepDone; fails[i] {
				steps[i].State = StepRefused
			}
		case MoveAsk:
			if len(asked) > 0 {
				t.Fatalf("two questions: %s", say)
			}
			var ticked []string
			for _, s := range steps {
				if s.State == StepWaiting {
					asked[s.ID] = true
					if !off[s.ID] {
						ticked = append(ticked, s.ID)
					}
				}
			}
			// the card shows what falls away, the person sends what is left
			seen := Preview(steps, ticked)
			ticked = nil
			for _, s := range seen {
				if s.State == StepWaiting {
					ticked = append(ticked, s.ID)
				}
			}
			var ok bool
			if steps, ok = Agree(steps, ticked); !ok {
				t.Fatalf("the answer the card made is refused: %s", say)
			}
		default:
			t.Fatalf("%s with an answered question: %s", move, say)
		}
	}
	byID := func(id string) PlanStep {
		return steps[slices.IndexFunc(steps, func(s PlanStep) bool { return s.ID == id })]
	}
	if !slices.IsSorted(sent) || len(slices.Compact(slices.Clone(sent))) != len(sent) {
		t.Fatalf("sent %v: %s", sent, say)
	}
	for i, s := range steps {
		if s.open() {
			t.Fatalf("%s is left open: %s", s.ID, say)
		}
		held := false
		for _, b := range steps[:i] {
			held = held || b.Important && b.State != StepDone && (b.State != StepSkipped || b.Reason != WhyCondition)
		}
		for _, id := range s.Needs {
			held = held || byID(id).State != StepDone
		}
		went := slices.Contains(sent, i)
		switch {
		case went && held:
			t.Fatalf("%s went past a step that holds it: %s", s.ID, say)
		case went && asked[s.ID] && off[s.ID]:
			t.Fatalf("%s went unticked: %s", s.ID, say)
		case !went && !held && s.Reason != WhyCondition && !off[s.ID] && s.State != StepRejected:
			t.Fatalf("%s is lost as %s/%s: %s", s.ID, s.State, s.Reason, say)
		}
	}
	if e := EndOf(steps, NotStopped); e.Status == StatusOK && slices.ContainsFunc(steps, PlanStep.missed) {
		t.Fatalf("ok with a step not done: %s", say)
	}
}
