package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/telemetry"
)

// Runs people start over an object: a scenario with a trigger of type object, a review say. It runs
// the way a conversation turn does, without a conversation: its input carries the fields the scenario
// reads, its state_ops change only the fields it writes. Transitions may ask for its result in checks.

var (
	// ErrNoAction: the scenario is not one people start over the object.
	ErrNoAction = errors.New("the scenario is not started over an object")
	// ErrActionBusy: a run of the scenario over this object is under way.
	ErrActionBusy = errors.New("a run of this scenario over the object is under way")
)

// NotReadyError: the checks of a transition say what keeps it from starting.
type NotReadyError struct{ Problems []string }

func (e *NotReadyError) Error() string { return "not ready: " + strings.Join(e.Problems, "; ") }

// objectRunInput is what a run started over an object carries from the command.
type objectRunInput struct {
	Rev int64 `json:"rev"`
}

// ActionView is a scenario people may start over the object, as the snapshot shows it: Ran is the
// revision of the state its last successful run left (0 – never ran), Running – a run is under way,
// Stale – a person or a conversation changed a field it reads after that run. What other runs over
// the object wrote does not make it stale: a critic's notes do not change what a retelling read.
type ActionView struct {
	Scenario string `json:"scenario"`
	Label    string `json:"label"`
	Ran      int64  `json:"ran"`
	Running  bool   `json:"running"`
	Stale    bool   `json:"stale"`
	// Problems are what keeps the scenario from starting now, by the checks of the package.
	Problems []string `json:"problems,omitempty"`
}

// actionViews are the scenarios over the object as the context of its checks has them.
func actionViews(o objectRow, cc checkContext) []ActionView {
	out := []ActionView{}
	for _, a := range o.Spec.Actions {
		av := ActionView{Scenario: a.Scenario, Label: a.Label, Ran: cc.ran[a.Scenario], Running: cc.running[a.Scenario], Stale: cc.stale[a.Scenario]}
		if !o.frozen() {
			av.Problems = actionProblems(o, a, cc)
		}
		out = append(out, av)
	}
	return out
}

// stale says whether a field the scenario reads changed after rev by people or a conversation, not by a
// run of a scenario over the object or of an event with its key.
// A change of a field the scenario writes does not count: people answering its output – closing a
// remark, say – do not change what it read.
// A step of a preparation is stale also after a write of a scenario that is no step of it: steps are the
// scenarios of the preparation, empty for others. Nobody presses their button to look again.
func stale(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, objectID uuid.UUID, rev int64, reads, writes, steps []string) (bool, error) {
	var s bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM object_fields f LEFT JOIN runs r ON r.id = f.run_id
		               WHERE f.object_id = $1 AND f.rev > $2
		                 AND (cardinality($3::text[]) = 0 OR split_part(f.path, '/', 1) = ANY($3))
		                 AND NOT (split_part(f.path, '/', 1) = ANY($4))
		                 AND (r.id IS NULL OR r.envelope -> 'conversation' IS NOT NULL OR cardinality($5::text[]) > 0 AND r.scenario <> ALL($5)))`,
		objectID, rev, reads, writes, nonNil(steps)).Scan(&s)
	return s, err
}

// StartObjectRun starts a scenario over the object on revision rev for a person with a role on it.
func (e *Engine) StartObjectRun(ctx context.Context, objectID, scenario string, rev int64, who audit.Actor) (string, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := e.startObjectRun(ctx, tx, objectID, scenario, &rev, who, initiatorOf(who), "", nil)
	if err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// startObjectRun is StartObjectRun in tx; without at the run starts on the state as tx leaves it. from is the
// run whose answer starts it, "" for a person; mark is the preparation it is a step of. A refusal writes nothing.
func (e *Engine) startObjectRun(ctx context.Context, tx pgx.Tx, objectID, scenario string, at *int64, who audit.Actor, by Initiator, from string, mark *PrepareMark) (string, error) {
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return "", err
	}
	rev := o.Rev
	if at != nil {
		rev = *at
	}
	if o.ArchivedAt != nil {
		return "", ErrArchived
	}
	if !slices.ContainsFunc(o.Spec.Actions, func(a ObjectAction) bool { return a.Scenario == scenario }) {
		return "", fmt.Errorf("%s: %w", scenario, ErrNoAction)
	}
	if rev != o.Rev {
		return "", fmt.Errorf("revision %d, current %d: %w", rev, o.Rev, ErrRevConflict)
	}
	if o.frozen() {
		return "", ErrFrozen
	}
	cv, err := ConnectionVersion(ctx, tx, o.Agent, o.Connection)
	if err != nil {
		return "", err
	}
	pkg := cv.Package
	conn, ok := pkg.Connections[o.Connection]
	if !ok {
		return "", fmt.Errorf("%s/%s: %w", o.Agent, o.Connection, ErrNoConnection)
	}
	if !slices.Contains(conn.Scenarios, scenario) {
		return "", fmt.Errorf("%s in %s: %w", scenario, o.Connection, ErrNotEnabled)
	}
	if i := slices.IndexFunc(o.Spec.Actions, func(a ObjectAction) bool { return a.Scenario == scenario }); o.Spec.Actions[i].Checks != "" {
		cc, err := e.checkContext(ctx, tx, o)
		if err != nil {
			return "", err
		}
		if ps := actionProblems(o, o.Spec.Actions[i], cc); len(ps) > 0 {
			return "", &NotReadyError{Problems: ps}
		}
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE object_id = $1 AND scenario = $2 AND state <> 'done'
		AND NOT (state = 'recording' AND status = 'cancelled'))`,
		o.ID, scenario).Scan(&busy); err != nil {
		return "", err
	}
	if busy {
		return "", ErrActionBusy
	}
	versionID := cv.VersionID
	payload, _ := json.Marshal(objectRunInput{Rev: rev})
	if d, err := e.startAllowed(ctx, tx, o.Agent); err != nil {
		return "", err
	} else if d != nil {
		return "", d
	}
	env := Envelope{Trigger: Trigger{Type: TriggerObject, Source: scenario}, Connection: o.Connection,
		Object: Object{Key: o.Key, ID: o.ID.String()}, Initiator: by, ReceivedAt: e.now(), Payload: payload, StartedBy: from, Prepare: mark,
		Shadow: cv.Shadow()}
	env.Trace = telemetry.New("")
	envJSON, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	id := uuid.New()
	oid := o.ID
	org, err := insertRun(ctx, tx, newRun{ID: id, VersionID: versionID, Agent: o.Agent, Scenario: scenario, Env: env,
		EnvJSON: envJSON, ObjectID: &oid})
	if err != nil {
		return "", err
	}
	if err := e.emitRunStart(ctx, tx, id, o.Agent, &oid); err != nil {
		return "", err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectRun, o.ID.String(), map[string]any{"scenario": scenario, "rev": rev, "run_id": id}); err != nil {
		return "", err
	}
	if err := runEvent(ctx, tx, objectStream(o.ID), id, "", scenario, "accepted", "", ""); err != nil {
		return "", err
	}
	if _, err := e.client.InsertTx(ctx, tx, stepArgs{RunID: id.String(), Org: org}, nil); err != nil {
		return "", err
	}
	return id.String(), nil
}

// objectRunInput builds the input of a run started over an object: the object with the fields the
// scenario reads; a run of an event with its key has the event next to it (spec 017).
func (e *Engine) objectRunInput(ctx context.Context, r runRow) (json.RawMessage, error) {
	obj, err := e.objectInput(ctx, r.Env.Object.ID, r.Scn)
	if err != nil {
		return nil, err
	}
	if so := r.Scn.Object; so != nil && len(so.Reads) > 0 {
		state := map[string]any{}
		for _, f := range so.Reads {
			if v, ok := obj.State[f]; ok {
				state[f] = v
			}
		}
		obj.State = state
		missing := []string{}
		for _, m := range obj.Missing {
			if slices.Contains(so.Reads, m) {
				missing = append(missing, m)
			}
		}
		obj.Missing = missing
	}
	in := map[string]any{"object": obj}
	if r.Env.Trigger.Type != TriggerObject {
		in["event"] = json.RawMessage(r.Env.Payload)
	}
	return json.Marshal(in)
}

// writable says why an operation of a scenario started over an object may not change its field, or "".
func writable(r runRow, ops []object.Op) string {
	so := r.Scn.Object
	if so == nil {
		return ""
	}
	var bad []string
	for _, op := range ops {
		if !slices.Contains(so.Writes, op.Field) && !slices.Contains(bad, op.Field) {
			bad = append(bad, op.Field)
		}
	}
	if len(bad) == 0 {
		return ""
	}
	return fmt.Sprintf("this scenario may change only %v, not %v", so.Writes, bad)
}

// ranAt reads, for every scenario started over the object, the revision its last successful run left
// and whether a run is under way. A run that changed nothing left the revision it read.
func ranAt(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, objectID uuid.UUID) (map[string]int64, map[string]bool, error) {
	ran, running := map[string]int64{}, map[string]bool{}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (r.scenario) r.scenario, r.state, r.status,
		       coalesce((SELECT max((e.data ->> 'rev')::bigint) FROM object_events e
		                 WHERE e.object_id = r.object_id AND e.type = 'state' AND e.data ->> 'run_id' = r.id::text),
		                (r.input -> 'object' ->> 'rev')::bigint, 0)
		FROM runs r WHERE r.object_id = $1 AND r.envelope -> 'trigger' ->> 'type' = 'object'
		ORDER BY r.scenario, (r.state <> 'done') DESC, r.received_at DESC`, objectID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scenario, state, status string
		var rev int64
		if err := rows.Scan(&scenario, &state, &status, &rev); err != nil {
			return nil, nil, err
		}
		if state != "done" {
			running[scenario] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	ok, err := q.Query(ctx, `
		SELECT DISTINCT ON (r.scenario) r.scenario,
		       coalesce((SELECT max((e.data ->> 'rev')::bigint) FROM object_events e
		                 WHERE e.object_id = r.object_id AND e.type = 'state' AND e.data ->> 'run_id' = r.id::text),
		                (r.input -> 'object' ->> 'rev')::bigint, 0)
		FROM runs r WHERE r.object_id = $1 AND r.envelope -> 'trigger' ->> 'type' = 'object' AND r.state = 'done' AND r.status = 'ok'
		ORDER BY r.scenario, r.received_at DESC`, objectID)
	if err != nil {
		return nil, nil, err
	}
	defer ok.Close()
	for ok.Next() {
		var scenario string
		var rev int64
		if err := ok.Scan(&scenario, &rev); err != nil {
			return nil, nil, err
		}
		ran[scenario] = rev
	}
	return ran, running, ok.Err()
}

// checkContext is what templates of checks and views see beyond the object: the revisions scenarios
// over the object left, which of them ran before a change of what they read, and the catalog of the
// installation when a template asks for it.
type checkContext struct {
	ran     map[string]int64
	running map[string]bool
	stale   map[string]bool
	base    any
	catalog any
	// arguments are the steps that give a function other arguments than it takes: they hold a publication.
	arguments []string
	// midway are the changes the model would make while it works and may not: they hold nothing.
	midway []DraftMidway
}

func (e *Engine) checkContext(ctx context.Context, tx pgx.Tx, o objectRow) (checkContext, error) {
	ran, running, err := ranAt(ctx, tx, o.ID)
	if err != nil {
		return checkContext{}, err
	}
	cc := checkContext{ran: ran, running: running, stale: map[string]bool{}}
	link, err := linkOf(ctx, tx, o.ID)
	if err != nil {
		return cc, err
	}
	if link != nil {
		cc.base = link.named()
	}
	for _, a := range o.Spec.Actions {
		if ran[a.Scenario] == 0 {
			continue
		}
		s, err := stale(ctx, tx, o.ID, ran[a.Scenario], nonNil(a.Reads), nonNil(a.Writes), stepsWith(o.Spec, a.Scenario))
		if err != nil {
			return cc, err
		}
		cc.stale[a.Scenario] = s
	}
	if slices.ContainsFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.Action == ActionPublish && t.From == o.Stage }) {
		if cc.arguments, err = e.argumentProblems(ctx, tx, o); err != nil {
			return cc, err
		}
		if link == nil {
			if cc.midway, err = e.heldMidway(ctx, tx, o); err != nil {
				return cc, err
			}
		}
	}
	if o.Spec.usesCatalog() {
		area, err := e.areaOf(ctx, o.Agent, &o.ID)
		if err != nil {
			return cc, err
		}
		c, err := e.listCatalog(ctx, area)
		if err != nil {
			return cc, err
		}
		cc.catalog = c
	}
	return cc, nil
}

// stepsWith are the steps of the preparation the scenario is one of, nil when it is of none.
func stepsWith(s ObjectSpec, scenario string) []string {
	for _, t := range s.Transitions {
		if t.Prepare == nil || !slices.ContainsFunc(t.Prepare.Steps, func(x PrepareStep) bool { return x.Scenario == scenario }) {
			continue
		}
		var out []string
		for _, x := range t.Prepare.Steps {
			out = append(out, x.Scenario)
		}
		return out
	}
	return nil
}

// usesCatalog: a template of the object reads .catalog, so the catalog is worth reading.
func (s ObjectSpec) usesCatalog() bool {
	has := func(t string) bool { return strings.Contains(t, ".catalog") }
	for _, v := range s.Views {
		if has(v.Template) {
			return true
		}
	}
	for _, t := range s.Transitions {
		if has(t.Checks) || t.Prepare != nil && (has(t.Prepare.Notes) || has(t.Prepare.Questions)) {
			return true
		}
	}
	for _, a := range s.Actions {
		if has(a.Checks) {
			return true
		}
	}
	return false
}

func (cc checkContext) data(o objectRow) object.ParamsData {
	return object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title, Rev: o.Rev, Attrs: o.Attrs, State: o.State, From: o.Stage,
		Ran: cc.ran, Stale: cc.stale, Base: cc.base, Catalog: cc.catalog}
}

// transitionProblems renders the checks of a transition over the object: one problem a line.
func transitionProblems(o objectRow, tr TransitionView, cc checkContext) []string {
	d := cc.data(o)
	d.From, d.To = tr.From, tr.To
	ps := renderProblems("checks "+tr.To, tr.Checks, d)
	if tr.Action == ActionPublish {
		ps = append(ps, cc.arguments...)
	}
	return ps
}

// transitionNotes renders what could be better and does not hold the transition: one note a line.
func transitionNotes(o objectRow, tr TransitionView, cc checkContext) []string {
	if tr.Prepare == nil {
		return nil
	}
	d := cc.data(o)
	d.From, d.To = tr.From, tr.To
	return renderProblems("notes "+tr.To, tr.Prepare.Notes, d)
}

// actionProblems renders the checks of a scenario over the object.
func actionProblems(o objectRow, a ObjectAction, cc checkContext) []string {
	return renderProblems("checks "+a.Scenario, a.Checks, cc.data(o))
}

func renderProblems(name, text string, d object.ParamsData) []string {
	if text == "" {
		return nil
	}
	out, err := object.RenderView(name, text, d)
	if err != nil {
		return []string{"checks: " + err.Error()}
	}
	var ps []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ps = append(ps, l)
		}
	}
	return ps
}
