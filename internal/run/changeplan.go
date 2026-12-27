package run

import "slices"

// The changes of one run are a plan: the steps of the scenario in their order, each with its own end. What happens
// next is decided here and nowhere else, by the steps alone: no database, no clock, no systems. The core, the preview of
// an answer and the status of the run ask the same functions, so they never tell different things.

// StepState is where a step of the plan is.
type StepState string

const (
	// StepPlanned waits for its turn; an approved step is planned too.
	StepPlanned StepState = "planned"
	// StepWaiting is in the open question.
	StepWaiting StepState = "waiting"
	// StepDone: the system confirmed the change.
	StepDone StepState = "done"
	// StepRefused did not leave, or the system said no.
	StepRefused StepState = "refused"
	// StepUnknown left, and no answer came.
	StepUnknown StepState = "unknown"
	// StepSkipped: its condition does not hold, or a step it needs is not done.
	StepSkipped StepState = "skipped"
	// StepRejected: people said no to the whole rest, or did not answer in time.
	StepRejected StepState = "rejected"
	// StepDeclined: the person unticked the step, or one it stands on.
	StepDeclined StepState = "declined"
	// StepNotRun: an important step before it is not done, the run was stopped, or it is in shadow.
	StepNotRun StepState = "not_run"
)

// Why a step is in a state that has several.
const (
	WhyCondition = "condition" // skipped: the model left the step out, or one it needs was left out
	WhyValue     = "value"     // skipped: the answer of a step before it has no value for it
	WhyNeeds     = "needs"     // skipped, declined: a step it needs is not done, is unticked
	WhyImportant = "important" // declined, not_run: an important step before it
	WhyPerson    = "person"    // declined: unticked by hand
	WhyStopped   = "stopped"   // not_run: the run ended before its turn
	WhyShadow    = "shadow"    // not_run: the run is in shadow
)

// PlanStep is a step as the rules see it.
type PlanStep struct {
	ID        string
	Important bool
	// Needs are the steps before it that it stands on.
	Needs []string
	// Ask: a person has to agree; Approved: they did.
	Ask, Approved bool
	State         StepState
	Reason        string
	// Detail is the id of the step the reason is about; of a refused one, what refused it.
	Detail string
}

func (s PlanStep) open() bool { return s.State == StepPlanned || s.State == StepWaiting }

// counted says whether the step is in "4 of 5": one left out by its condition, unticked by a person or kept in shadow
// is nobody's failure.
func (s PlanStep) counted() bool {
	return s.State != StepDeclined && (s.State != StepSkipped || s.Reason != WhyCondition) && (s.State != StepNotRun || s.Reason != WhyShadow)
}

// missed: the step should have been done and was not.
func (s PlanStep) missed() bool { return !s.open() && s.State != StepDone && s.counted() }

// PlanMove is what the core does next.
type PlanMove string

const (
	MoveSend   PlanMove = "send"   // make the change of Step
	MoveAsk    PlanMove = "ask"    // open the question about the waiting steps
	MoveWait   PlanMove = "wait"   // the question is open
	MoveFinish PlanMove = "finish" // nothing is left to do
)

// Next settles the steps whose end is clear already and says what to do. stopped: the run was stopped, or the agent,
// its organization or its connection was. The steps are changed in place; Step is the index of the one to send.
func Next(steps []PlanStep, stopped bool) (move PlanMove, step int) {
	settle(steps, stopped)
	for i, s := range steps {
		if s.State == StepWaiting {
			return MoveWait, i
		}
	}
	for i, s := range steps {
		if s.State != StepPlanned {
			continue
		}
		if !s.Ask || s.Approved {
			return MoveSend, i
		}
		// everything after the first step that asks waits with it: one question for the rest
		for j := i; j < len(steps); j++ {
			if steps[j].State == StepPlanned {
				steps[j].State = StepWaiting
			}
		}
		return MoveAsk, i
	}
	return MoveFinish, -1
}

// settle ends the steps that cannot go any more. A step stands only on steps before it, so one pass is enough.
func settle(steps []PlanStep, stopped bool) {
	at := make(map[string]int, len(steps))
	missed, unticked := -1, -1 // the first important step that is not done, that is unticked
	for i := range steps {
		s := &steps[i]
		if s.open() {
			var lost, off, left = -1, -1, -1
			for _, id := range s.Needs {
				n, ok := at[id]
				switch {
				case !ok: // a package with such a step is not published
				case steps[n].missed():
					lost = first(lost, n)
				case steps[n].State == StepDeclined:
					off = first(off, n)
				case steps[n].State == StepSkipped:
					left = first(left, n)
				}
			}
			end := func(state StepState, reason string, about int) {
				s.State, s.Reason, s.Detail = state, reason, ""
				if about >= 0 {
					s.Detail = steps[about].ID
				}
			}
			switch {
			case stopped:
				end(StepNotRun, WhyStopped, -1)
			case missed >= 0:
				end(StepNotRun, WhyImportant, missed)
			case lost >= 0:
				end(StepSkipped, WhyNeeds, lost)
			case unticked >= 0:
				end(StepDeclined, WhyImportant, unticked)
			case off >= 0:
				end(StepDeclined, WhyNeeds, off)
			case left >= 0:
				end(StepSkipped, WhyCondition, left)
			}
		}
		at[s.ID] = i
		if s.Important && s.missed() {
			missed = first(missed, i)
		}
		if s.Important && s.State == StepDeclined {
			unticked = first(unticked, i)
		}
	}
}

func first(have, i int) int {
	if have >= 0 && have < i {
		return have
	}
	return i
}

// Preview is what becomes of the steps when only the ticked ones of the open question are agreed to: a waiting step
// that is not ticked is declined, and with it the ones that stand on it. The steps given are not changed.
func Preview(steps []PlanStep, ticked []string) []PlanStep {
	out := slices.Clone(steps)
	for i := range out {
		// a step that falls with another says so, whether it was unticked too or not
		settle(out[:i+1], false)
		if out[i].State == StepWaiting && !slices.Contains(ticked, out[i].ID) {
			out[i].State, out[i].Reason, out[i].Detail = StepDeclined, WhyPerson, ""
		}
	}
	return out
}

// Agree applies a yes to the ticked steps. ok is false when the list is not what Preview leaves of it: the person has
// seen something else, and nothing is changed. An empty list is a no.
func Agree(steps []PlanStep, ticked []string) (out []PlanStep, ok bool) {
	for _, id := range ticked {
		if !slices.ContainsFunc(steps, func(s PlanStep) bool { return s.ID == id && s.State == StepWaiting }) {
			return steps, false
		}
	}
	if len(ticked) == 0 {
		return Reject(steps), true
	}
	out = Preview(steps, ticked)
	for i := range out {
		if out[i].State == StepWaiting {
			out[i].State, out[i].Approved = StepPlanned, true
		} else if slices.Contains(ticked, out[i].ID) {
			return steps, false
		}
	}
	return out, true
}

// Reject is a no to the whole question, or no answer in time.
func Reject(steps []PlanStep) []PlanStep {
	out := slices.Clone(steps)
	for i := range out {
		if out[i].State == StepWaiting {
			out[i].State, out[i].Reason, out[i].Detail = StepRejected, "", ""
		}
	}
	return out
}

// PlanEnd is how a run with a plan ended.
type PlanEnd struct {
	Status string
	// Done of Total: the steps that count.
	Done, Total int
	// Silent: nobody is answered, the run is only recorded.
	Silent bool
}

// PlanStop is what ended the run before its plan did.
type PlanStop int

const (
	NotStopped    PlanStop = iota
	StoppedByUser          // a person stopped the run
	StoppedAgent           // the agent, its organization or its connection was stopped
)

// EndOf is the status of a finished plan.
func EndOf(steps []PlanStep, stop PlanStop) PlanEnd {
	var e PlanEnd
	rejected := false
	for _, s := range steps {
		if !s.counted() {
			continue
		}
		e.Total++
		if s.State == StepDone {
			e.Done++
		}
		rejected = rejected || s.State == StepRejected
	}
	switch {
	case stop == StoppedAgent:
		e.Status, e.Silent = StatusSuspended, true
	case stop == StoppedByUser:
		e.Status, e.Silent = StatusCancelled, true
	case rejected:
		e.Status = StatusCancelled
	case e.Done == e.Total:
		e.Status = StatusOK
	case e.Done > 0:
		e.Status = StatusPartial
	default:
		e.Status, e.Silent = StatusFailed, true
	}
	return e
}
