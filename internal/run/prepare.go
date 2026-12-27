package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/object"
)

// The preparation of a transition: the scenarios over the object that lead to it, one after another without
// a word of a person in between. The package names them and their order, the core starts them, counts the
// one repair and stops. How it goes is an event of the object; the run of a step carries the id.

// PrepareAction is the name a conversation starts the preparation by, in spec.starts beside the scenarios.
const PrepareAction = "@prepare"

const prepareEvent = "prepare"

// beforeEvent keeps what the steps may write as it was before the repair: the events of the state are not a
// place to take it from, they are dropped with age.
const beforeEvent = "prepare.before"

type beforeData struct {
	ID     string                     `json:"id"`
	Values map[string]json.RawMessage `json:"values"`
}

// PrepareSpec is the preparation a transition declares.
type PrepareSpec struct {
	Label string        `json:"label"`
	Steps []PrepareStep `json:"steps"`
	// Repair is the step that runs once more when all of them are done and the checks still hold the transition.
	Repair string `json:"repair,omitempty"`
	// Notes is the template of what could be better and holds nothing, a line each; the snapshot does not show it.
	Notes string `json:"notes,omitempty"`
	// Questions is the template of what only a person can answer before it goes on; the snapshot does not show it.
	Questions string `json:"questions,omitempty"`
}

// PrepareStep is a scenario over the object with the words for it while it runs.
type PrepareStep struct {
	Scenario string `json:"scenario"`
	Label    string `json:"label"`
	// Once: a run that ended well is enough, whatever changed after it. A step that asks people questions would
	// ask new ones after every answer.
	Once bool `json:"once,omitempty"`
}

// PrepareMark ties a run to the preparation that started it.
type PrepareMark struct {
	ID string `json:"id"`
	To string `json:"to"`
}

// States of a preparation.
const (
	PrepareRunning = "running"
	PrepareReady   = "ready"
	// PrepareBlocked: the steps are done and the checks hold the transition.
	PrepareBlocked = "blocked"
	// PrepareStopped: a person stopped it or changed what its steps read.
	PrepareStopped = "stopped"
	// PrepareFailed: a step did not come to its end.
	PrepareFailed = "failed"
)

// Reasons of a preparation that stopped.
const (
	PrepareChanged     = "changed"
	PrepareInterrupted = "interrupted"
	// PrepareInvalid: what the step wrote did not pass the checks, and none of it was kept.
	PrepareInvalid = "invalid"
	PrepareError   = "error"
)

// Preparation is how the preparation of a transition goes or ended.
type Preparation struct {
	ID    string `json:"id"`
	To    string `json:"to"`
	State string `json:"state"`
	// First is a scenario over the object that runs before the steps: it mends what they are made of.
	First string `json:"first,omitempty"`
	// Step is the scenario that runs, or the last one; Repairing says it runs to repair.
	Step      string `json:"step,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Repairing bool   `json:"repairing,omitempty"`
	// Repaired: the one repair is spent; Restored: it made nothing better and was taken back.
	Repaired bool `json:"repaired,omitempty"`
	Restored bool `json:"restored,omitempty"`
	// Reason is changed, interrupted, invalid or error; Detail is what a step failed with, for who looks closer;
	// Problems are what holds the transition.
	Reason   string   `json:"reason,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	Problems []string `json:"problems,omitempty"`
	// Rev is the revision of the object when it was written: past it the outcome is about an older state.
	Rev int64     `json:"rev"`
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	// Done are the steps that ran since the start or the repair; Before is the state before the repair.
	Done   []string       `json:"done,omitempty"`
	Before *prepareBefore `json:"before,omitempty"`
	// TrialIDs are the trials on real inputs it started when it came to be ready, TrialsHeld why there are fewer
	// than inputs; Trials is how they go, in the snapshot.
	TrialIDs   []uuid.UUID `json:"trial_ids,omitempty"`
	TrialsHeld string      `json:"trials_held,omitempty"`
	Trials     *TrialsDone `json:"trials,omitempty"`
}

type prepareBefore struct {
	Problems int `json:"problems"`
}

// coreActor is the core that goes on with a preparation or stops it on a change.
var coreActor = audit.System("charter")

// ErrNoPreparation means the transition declares no preparation, or none goes on.
var ErrNoPreparation = errors.New("nothing to prepare or to stop")

// lastPreparation is the latest preparation of the object, nil without one.
func lastPreparation(ctx context.Context, q Querier, objectID uuid.UUID) (*Preparation, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT data FROM object_events WHERE object_id = $1 AND type = $2 ORDER BY seq DESC LIMIT 1`, objectID, prepareEvent).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := &Preparation{}
	return p, json.Unmarshal(raw, p)
}

// preparationNow is lastPreparation for people: one whose run is over and which nobody led on – a core of an
// earlier release ended it – is interrupted and may be started again.
func preparationNow(ctx context.Context, q Querier, objectID uuid.UUID) (*Preparation, error) {
	p, err := lastPreparation(ctx, q, objectID)
	if err != nil || p == nil || p.State != PrepareRunning {
		return p, err
	}
	var goes bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE id::text = $1 AND state <> 'done')`, p.RunID).Scan(&goes); err != nil {
		return nil, err
	}
	if !goes {
		p.State, p.Reason = PrepareStopped, PrepareInterrupted
	}
	return p, nil
}

// save writes the preparation as it is now into the log of the object.
func (p *Preparation) save(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, now time.Time) error {
	p.At = now.UTC()
	if err := tx.QueryRow(ctx, `SELECT rev FROM objects WHERE id = $1`, objectID).Scan(&p.Rev); err != nil {
		return err
	}
	_, err := appendEvent(ctx, tx, objectID, prepareEvent, p)
	return err
}

// prepared is the transition out of the current stage with its preparation; to may be empty.
func (o objectRow) prepared(to string) (TransitionView, bool) {
	i := slices.IndexFunc(o.Spec.Transitions, func(t TransitionView) bool {
		return t.From == o.Stage && t.Prepare != nil && (to == "" || t.To == to)
	})
	if i < 0 {
		return TransitionView{}, false
	}
	return o.Spec.Transitions[i], true
}

// nextStep is the first step that never ran, ran before a change of what it reads or before the step it
// follows; "" when all are done. A step that runs once is done after its first run and keeps no order.
func nextStep(p *PrepareSpec, cc checkContext) string {
	var before int64
	for _, s := range p.Steps {
		ran := cc.ran[s.Scenario]
		if ran == 0 || !s.Once && (cc.stale[s.Scenario] || ran < before) {
			return s.Scenario
		}
		if !s.Once {
			before = ran
		}
	}
	return ""
}

// StartPrepare starts the preparation of the transition to stage to; started is false when one goes on
// already or everything is ready.
func (e *Engine) StartPrepare(ctx context.Context, objectID, to string, who audit.Actor) (p Preparation, started bool, err error) {
	return e.StartPrepareFrom(ctx, objectID, to, "", who)
}

// StartPrepareFrom is StartPrepare with a scenario over the object before its steps, whatever ran already.
func (e *Engine) StartPrepareFrom(ctx context.Context, objectID, to, first string, who audit.Actor) (p Preparation, started bool, err error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return p, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if p, started, err = e.startPrepare(ctx, tx, objectID, to, first, who, initiatorOf(who)); err != nil || !started {
		return p, false, err
	}
	return p, true, tx.Commit(ctx)
}

// startPrepare is StartPrepare in tx. A refusal writes nothing.
func (e *Engine) startPrepare(ctx context.Context, tx pgx.Tx, objectID, to, first string, who audit.Actor, by Initiator) (Preparation, bool, error) {
	o, err := e.loadObject(ctx, tx, objectID, true)
	switch {
	case err != nil:
		return Preparation{}, false, err
	case o.ArchivedAt != nil:
		return Preparation{}, false, ErrArchived
	case o.frozen():
		return Preparation{}, false, ErrFrozen
	}
	tr, ok := o.prepared(to)
	if !ok {
		return Preparation{}, false, ErrNoPreparation
	}
	if missing := object.Missing(o.Fields, o.State); tr.Requires == "complete" && len(missing) > 0 {
		return Preparation{}, false, &IncompleteError{Missing: missing}
	}
	last, err := preparationNow(ctx, tx, o.ID)
	if err != nil {
		return Preparation{}, false, err
	}
	if last != nil && last.State == PrepareRunning && last.To == tr.To {
		return *last, false, nil
	}
	if first != "" && !slices.ContainsFunc(o.Spec.Actions, func(a ObjectAction) bool { return a.Scenario == first }) {
		return Preparation{}, false, ErrNoAction
	}
	p := &Preparation{ID: uuid.NewString(), To: tr.To, State: PrepareRunning, By: who.Name, First: first}
	started, err := e.leadOn(ctx, tx, o, tr, p, who, by)
	if err != nil || !started {
		p.ID = "" // it is written nowhere
		return *p, false, err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectPrepare, o.ID.String(), map[string]any{"to": tr.To, "preparation": p.ID}); err != nil {
		return *p, false, err
	}
	return *p, true, p.save(ctx, tx, o.ID, e.now())
}

// leadOn takes the preparation to its next step or to its end: started says a run began. The caller saves it.
func (e *Engine) leadOn(ctx context.Context, tx pgx.Tx, o objectRow, tr TransitionView, p *Preparation, who audit.Actor, by Initiator) (bool, error) {
	cc, err := e.checkContext(ctx, tx, o)
	if err != nil {
		return false, err
	}
	step := nextStep(tr.Prepare, cc)
	if p.First != "" && p.Step == "" {
		step = p.First
	}
	if step == "" {
		p.Problems = transitionProblems(o, tr, cc)
		switch {
		case len(p.Problems) == 0:
			p.State, p.Repairing = PrepareReady, false
			return false, nil
		case tr.Prepare.Repair == "" || p.Repaired:
			p.State, p.Repairing = PrepareBlocked, false
			if p.Before != nil && len(p.Problems) >= p.Before.Problems {
				return false, e.takeBack(ctx, tx, o, tr, p)
			}
			return false, nil
		}
		step, p.Done = tr.Prepare.Repair, nil
		p.Repaired, p.Repairing = true, true
		p.Before = &prepareBefore{Problems: len(p.Problems)}
		kept := beforeData{ID: p.ID, Values: map[string]json.RawMessage{}}
		for _, f := range writtenBy(o, tr.Prepare) {
			if kept.Values[f], err = json.Marshal(o.State[f]); err != nil {
				return false, err
			}
		}
		if _, err := appendEvent(ctx, tx, o.ID, beforeEvent, kept); err != nil {
			return false, err
		}
	} else if slices.Contains(p.Done, step) {
		// it ran and is to run again: something it reads never comes to rest
		p.State, p.Reason, p.Detail, p.Repairing = PrepareFailed, PrepareError, fmt.Sprintf("%s does not settle", step), false
		return false, nil
	} else {
		p.Repairing = false
	}
	id, err := e.startObjectRun(ctx, tx, o.ID.String(), step, nil, who, by, "", &PrepareMark{ID: p.ID, To: p.To})
	if err != nil {
		return false, err
	}
	p.Step, p.RunID, p.Done, p.Problems = step, id, append(p.Done, step), nil
	return true, nil
}

// writtenBy are the fields the repair and the steps after it write.
func writtenBy(o objectRow, pr *PrepareSpec) []string {
	var fields []string
	at := slices.IndexFunc(pr.Steps, func(s PrepareStep) bool { return s.Scenario == pr.Repair })
	for _, s := range pr.Steps[max(at, 0):] {
		for _, a := range o.Spec.Actions {
			if a.Scenario == s.Scenario {
				fields = append(fields, a.Writes...)
			}
		}
	}
	slices.Sort(fields)
	return slices.Compact(fields)
}

// takeBack returns the fields the repair and the steps after it write to what they were before: a repair that
// made nothing better leaves no trace. It is written as the last step, so nothing it changes is stale. Without
// what was kept nothing is touched.
func (e *Engine) takeBack(ctx context.Context, tx pgx.Tx, o objectRow, tr TransitionView, p *Preparation) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT data FROM object_events WHERE object_id = $1 AND type = $2 AND data ->> 'id' = $3 ORDER BY seq DESC LIMIT 1`,
		o.ID, beforeEvent, p.ID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var kept beforeData
	if err := json.Unmarshal(raw, &kept); err != nil {
		return err
	}
	state := maps.Clone(o.State)
	var changed []string
	for _, f := range writtenBy(o, tr.Prepare) {
		was, ok := kept.Values[f]
		if !ok {
			continue
		}
		var v any
		if err := json.Unmarshal(was, &v); err != nil {
			return err
		}
		if reflect.DeepEqual(v, o.State[f]) {
			continue
		}
		if v == nil {
			delete(state, f)
		} else {
			state[f] = v
		}
		changed = append(changed, f)
	}
	if len(changed) == 0 {
		return nil
	}
	p.Restored = true
	if err := e.writeState(ctx, tx, o, state, changed, FieldSource{Source: "conversation", RunID: p.RunID, By: o.Agent}, nil); err != nil {
		return err
	}
	after, err := e.loadObject(ctx, tx, o.ID.String(), true)
	if err != nil {
		return err
	}
	cc, err := e.checkContext(ctx, tx, after)
	if err != nil {
		return err
	}
	p.Problems = transitionProblems(after, tr, cc)
	return nil
}

// stepEnded leads the preparation on when the run of its step is done, in the transaction that ends the run.
func (e *Engine) stepEnded(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, runID string, env Envelope, status, errText string) error {
	o, err := e.loadObject(ctx, tx, objectID.String(), true)
	if err != nil {
		return err
	}
	p, err := lastPreparation(ctx, tx, o.ID)
	if err != nil {
		return err
	}
	if p == nil || p.ID != env.Prepare.ID || p.State != PrepareRunning || p.RunID != runID {
		return nil // stopped meanwhile
	}
	tr, ok := o.prepared(p.To)
	switch {
	case status == StatusCancelled:
		p.State = PrepareStopped
	case status == StatusInvalid:
		p.State, p.Reason, p.Detail = PrepareFailed, PrepareInvalid, strings.TrimPrefix(errText, validationPrefix)
	case status != StatusOK:
		p.State, p.Reason, p.Detail = PrepareFailed, PrepareError, errText
	case !ok:
		p.State, p.Reason = PrepareStopped, PrepareChanged // the package of the object is another now
	default:
		onBehalf, _ := uuid.Parse(env.Initiator.Account)
		who := coreActor
		who.OnBehalf = onBehalf
		_, err := e.leadOn(ctx, tx, o, tr, p, who, env.Initiator)
		var notReady *NotReadyError
		switch {
		case errors.As(err, &notReady):
			p.State, p.Problems = PrepareBlocked, notReady.Problems
		case startRefused(err):
			p.State, p.Reason, p.Detail = PrepareFailed, PrepareError, err.Error()
		case err != nil:
			return err
		}
	}
	if p.State == PrepareReady {
		if err := e.tryPrepared(ctx, tx, o.ID, p); err != nil {
			return err
		}
	}
	return p.save(ctx, tx, o.ID, e.now())
}

// StopPrepare stops the preparation of the object: the run of its step is cut and writes nothing.
func (e *Engine) StopPrepare(ctx context.Context, objectID string, who audit.Actor) (Preparation, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return Preparation{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return Preparation{}, err
	}
	p, err := e.endPreparation(ctx, tx, o.ID, "", who.Name, who)
	if err != nil {
		return Preparation{}, err
	}
	if p == nil {
		return Preparation{}, ErrNoPreparation
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectPrepareStop, o.ID.String(), map[string]any{"to": p.To, "preparation": p.ID}); err != nil {
		return Preparation{}, err
	}
	return *p, tx.Commit(ctx)
}

// changedUnder stops the preparation when anybody but its step changed what its steps work with.
func (e *Engine) changedUnder(ctx context.Context, tx pgx.Tx, o objectRow, changed []string, src FieldSource) error {
	p, err := lastPreparation(ctx, tx, o.ID)
	if err != nil || p == nil || p.State != PrepareRunning || src.RunID != "" && src.RunID == p.RunID {
		return err // the step itself writes
	}
	if tr, ok := o.prepared(p.To); ok && !tr.Prepare.touches(o.Spec.Actions, p.Step, changed) {
		return nil
	}
	_, err = e.endPreparation(ctx, tx, o.ID, PrepareChanged, src.By, coreActor)
	return err
}

// touches says whether a step reads or writes one of the changed paths; one that runs once matters only while it
// runs.
func (p *PrepareSpec) touches(actions []ObjectAction, now string, changed []string) bool {
	for _, a := range actions {
		if !slices.ContainsFunc(p.Steps, func(s PrepareStep) bool { return s.Scenario == a.Scenario && (!s.Once || s.Scenario == now) }) {
			continue
		}
		if len(a.Reads) == 0 {
			return true
		}
		for _, c := range changed {
			f, _, _ := strings.Cut(c, "/")
			if slices.Contains(a.Reads, f) || slices.Contains(a.Writes, f) {
				return true
			}
		}
	}
	return false
}

// endPreparation stops the preparation that goes on, nil without one, and the run of its step. The caller
// holds the object.
func (e *Engine) endPreparation(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, reason, by string, who audit.Actor) (*Preparation, error) {
	p, err := lastPreparation(ctx, tx, objectID)
	if err != nil || p == nil || p.State != PrepareRunning {
		return nil, err
	}
	p.State, p.Reason, p.By = PrepareStopped, reason, by
	if err := p.save(ctx, tx, objectID, e.now()); err != nil {
		return nil, err
	}
	id, err := uuid.Parse(p.RunID)
	if err != nil {
		return p, nil
	}
	return p, e.cutUnderObject(ctx, tx, id, who, "the preparation is stopped")
}

// cutUnderObject cancels a run in a transaction that holds its object. The run takes its own rows before the
// object, so rows somebody holds are not waited for: such a run goes on, and its write is refused (stepOver).
func (e *Engine) cutUnderObject(ctx context.Context, tx pgx.Tx, id uuid.UUID, who audit.Actor, reason string) error {
	// between two attempts of a step no stage is open: there is nothing to lock then, and the run is cut too
	var open, free int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND status = 'running' AND kind = 'stage'`, id).Scan(&open); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM run_steps WHERE run_id = $1 AND status = 'running' AND kind = 'stage'
		FOR UPDATE SKIP LOCKED) s`, id).Scan(&free); err != nil {
		return err
	}
	if open != free {
		return nil
	}
	var r cancelled
	err := tx.QueryRow(ctx, `SELECT state, agent, scenario, idempotency_key FROM runs WHERE id = $1 FOR UPDATE SKIP LOCKED`, id).
		Scan(&r.state, &r.agent, &r.scenario, &r.idem)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !cancellable[r.state] {
		return nil
	}
	if err != nil {
		return err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	err = e.cancelRun(ctx, sp, id, r, who, reason)
	var pe *pgconn.PgError
	if errors.Is(err, errStale) || errors.As(err, &pe) && pe.ConstraintName == "run_steps_one_running_idx" {
		return sp.Rollback(ctx) // the run moved on meanwhile
	}
	if err != nil {
		return err
	}
	return sp.Commit(ctx)
}

// stepOver says a run was a step of a preparation that ended meanwhile: what it wrote is of a state nobody
// wants any more. The caller holds the object.
func stepOver(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, r runRow) (bool, error) {
	if r.Env.Prepare == nil {
		return false, nil
	}
	p, err := lastPreparation(ctx, tx, objectID)
	return p == nil || p.ID != r.Env.Prepare.ID || p.State != PrepareRunning, err
}
