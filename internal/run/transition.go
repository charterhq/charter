package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tools"
)

// A transition moves an object from one stage to the next on a person's command, not on a model's
// turn. Its run has no model step: the action's parameters come from the package template over the
// object on the revision the person saw. The wait is tied to the object: any change of the state
// closes it, a chat message does not. Approvers are roles on the object. The action runs once (as any
// action), and with its result the core writes the artifacts it reports and moves the stage.

var (
	// ErrRevConflict means the state changed after the revision the person confirmed.
	ErrRevConflict = errors.New("the object changed since this revision")
	// ErrNoTransition means the package has no transition from the object's stage to the one asked.
	ErrNoTransition = errors.New("no such transition from the current stage")
	// ErrTransitionBusy means a transition of the object is already under way.
	ErrTransitionBusy = errors.New("a transition of this object is under way")
)

// IncompleteError means the transition needs a complete state and fields are missing.
type IncompleteError struct{ Missing []string }

func (e *IncompleteError) Error() string {
	return "the state is not complete: " + strings.Join(e.Missing, ", ")
}

// transitionInput is what a transition run carries from the command to its preparing step.
type transitionInput struct {
	To  string `json:"to"`
	Rev int64  `json:"rev"`
	// Places are where the answers of a new agent go while it is in shadow, by connection: of @publish only.
	Places map[string]string `json:"places,omitempty"`
}

// checkTransitionAction asks the tools port whether the action of a transition may be called, before the
// run starts: no access, or a key the core cannot read, keeps the transition from starting.
func (e *Engine) checkTransitionAction(ctx context.Context, tx pgx.Tx, versionID uuid.UUID, agent, to, action string) error {
	if action == "" || strings.HasPrefix(action, "@") || e.drv.Tools == nil {
		return nil
	}
	if _, off := driver.NotConfigured("tools", e.drv.Tools); off {
		return nil // the run fails as not configured, people see why
	}
	scenario := TransitionPrefix + to
	var approval bool
	var own integration.OwnSystems
	if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_typeof(package -> 'scenarios' -> $2::text -> 'approval') = 'object', false), package -> 'systems'
		FROM agent_versions WHERE id = $1`, versionID, scenario).Scan(&approval, &own); err != nil {
		return err
	}
	err := e.drv.Tools.Check(ctx, driver.ToolScope{Agent: agent, Scenario: scenario, Declared: []string{action}, Via: driver.ViaAction,
		ApprovalRequested: approval, Systems: own}, action)
	var ke *tools.KeyError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ke):
		return &NotReadyError{Problems: []string{"no key for " + ke.Server}}
	case errors.Is(err, driver.ErrNotConnected):
		return &NotReadyError{Problems: []string{action + " is not connected in this installation"}}
	case errors.Is(err, driver.ErrDenied):
		return &NotReadyError{Problems: []string{"no access to " + action}}
	}
	return err
}

// StartTransition takes a person's command to move the object to stage to, on revision rev. The run
// prepares the parameters and opens the wait; people see it as a wait.opened event. A transition
// without an action moves the object at once and returns no run.
func (e *Engine) StartTransition(ctx context.Context, objectID, to string, rev int64, who audit.Actor) (string, error) {
	return e.StartTransitionWith(ctx, objectID, to, rev, nil, who)
}

// ErrPlaceNotConfirmed: nobody proved the right to a channel named for the answers.
var ErrPlaceNotConfirmed = errors.New("the right to write to this channel is not confirmed")

// StartTransitionWith is StartTransition with places: where the answers of a new agent go while it is in shadow, a
// channel by connection. They are among what people confirm. Asked for again with other places, the wait that is
// open closes and a new one opens.
func (e *Engine) StartTransitionWith(ctx context.Context, objectID, to string, rev int64, places map[string]string, who audit.Actor) (string, error) {
	by := who.Name
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return "", err
	}
	if o.ArchivedAt != nil {
		return "", ErrArchived
	}
	i := slices.IndexFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.From == o.Stage && t.To == to })
	if i < 0 {
		return "", fmt.Errorf("%s -> %s: %w", o.Stage, to, ErrNoTransition)
	}
	tr := o.Spec.Transitions[i]
	if rev != o.Rev {
		return "", fmt.Errorf("revision %d, current %d: %w", rev, o.Rev, ErrRevConflict)
	}
	if tr.Requires == "complete" {
		if missing := object.Missing(o.Fields, o.State); len(missing) > 0 {
			return "", &IncompleteError{Missing: missing}
		}
	}
	if tr.Checks != "" {
		cc, err := e.checkContext(ctx, tx, o)
		if err != nil {
			return "", err
		}
		if ps := transitionProblems(o, tr, cc); len(ps) > 0 {
			return "", &NotReadyError{Problems: ps}
		}
	}
	if len(places) > 0 {
		if tr.Action != ActionPublish {
			return "", &InvalidError{Problems: []string{"places are of a publication"}}
		}
		for _, conn := range sortedNames(places) {
			if ok, err := confirmedPlace(ctx, tx, Holder{Object: o.ID}, places[conn]); err != nil {
				return "", err
			} else if ok == nil {
				return "", fmt.Errorf("%s: %w", conn, ErrPlaceNotConfirmed)
			}
		}
	}
	if tr.Action == ActionPublish {
		if err := e.checkPublishCommand(ctx, o, tr, places, by); err != nil {
			return "", err
		}
		if err := e.supersedePlaces(ctx, tx, o.ID, places); err != nil {
			return "", err
		}
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE object_id = $1 AND scenario LIKE '@transition/%' AND state <> 'done'
		AND NOT (state = 'recording' AND status = 'cancelled'))`, o.ID).Scan(&busy); err != nil {
		return "", err
	}
	if busy {
		return "", ErrTransitionBusy
	}
	if tr.Action == "" {
		// a move people make: nothing to prepare or confirm, the stage moves now
		return "", e.moveObject(ctx, tx, o.ID, tr, who)
	}
	cv, err := ConnectionVersion(ctx, tx, o.Agent, o.Connection)
	if err != nil {
		return "", err
	}
	versionID := cv.VersionID
	if err := e.checkTransitionAction(ctx, tx, versionID, o.Agent, to, tr.Action); err != nil {
		return "", err
	}
	payload, _ := json.Marshal(transitionInput{To: to, Rev: rev, Places: places})
	if d, err := e.startAllowed(ctx, tx, o.Agent); err != nil {
		return "", err
	} else if d != nil {
		return "", d
	}
	env := Envelope{Trigger: Trigger{Type: "transition", Source: o.Stage + "->" + to}, Connection: o.Connection,
		Object: Object{Key: o.Key, ID: o.ID.String()}, Initiator: initiatorOf(who), ReceivedAt: e.now(), Payload: payload,
		Shadow: cv.Shadow()}
	env.Trace = telemetry.New("")
	envJSON, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	id := uuid.New()
	oid := o.ID
	org, err := insertRun(ctx, tx, newRun{ID: id, VersionID: versionID, Agent: o.Agent, Scenario: TransitionPrefix + to, Env: env,
		EnvJSON: envJSON, ObjectID: &oid})
	if err != nil {
		return "", err
	}
	if err := e.emitRunStart(ctx, tx, id, o.Agent, &oid); err != nil {
		return "", err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectTransition, o.ID.String(), map[string]any{"from": o.Stage, "to": to, "rev": rev, "run_id": id}); err != nil {
		return "", err
	}
	if _, err := e.client.InsertTx(ctx, tx, stepArgs{RunID: id.String(), Org: org}, nil); err != nil {
		return "", err
	}
	return id.String(), tx.Commit(ctx)
}

// moveObject moves the object along a transition without an action and commits tx.
func (e *Engine) moveObject(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, tr TransitionView, who audit.Actor) error {
	if _, err := tx.Exec(ctx, `UPDATE objects SET stage = $2 WHERE id = $1`, objectID, tr.To); err != nil {
		return err
	}
	if _, err := appendEvent(ctx, tx, objectID, "stage", map[string]any{"from": tr.From, "to": tr.To, "by": who.Name}); err != nil {
		return err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectStage, objectID.String(), map[string]any{"from": tr.From, "to": tr.To}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// prepareTransition renders the action's parameters from the object on the revision of the command;
// a state that changed since then ends the run, people start it again on what they see now.
func (e *Engine) prepareTransition(ctx context.Context, r runRow) (outcome, error) {
	var in transitionInput
	if err := json.Unmarshal(r.Env.Payload, &in); err != nil {
		return outcome{}, err
	}
	o, err := e.loadObject(ctx, e.pool, r.Env.Object.ID, false)
	if err != nil {
		return outcome{}, err
	}
	if o.Rev != in.Rev {
		return outcome{next: Recording, status: StatusCancelled, errText: "the state changed after the command: start the transition again"}, nil
	}
	tr := r.Scn.Transition
	params, err := object.Params(r.Scenario, tr.Params, object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title, Rev: o.Rev,
		Attrs: o.Attrs, State: o.State, From: tr.From, To: tr.To, Initiator: r.Env.Initiator.ID})
	if err != nil {
		return outcome{next: Recording, status: StatusFailed, errText: "transition parameters: " + err.Error()}, nil
	}
	if r.Scn.Action == ActionPublish {
		// the registry may have changed since the command: people see the refusal, not a wait
		ferr := ErrPublishOff
		if e.pkgs != nil {
			// what people confirm names the version it stands on
			if params, ferr = e.withBase(ctx, o.ID, params, in.Places); ferr == nil {
				var files []PublishFile
				var pub Publication
				files, pub, ferr = e.confirmed(ctx, params, Publication{ObjectAgent: r.Agent, ObjectID: o.ID, Owner: o.CreatedAccount}, true)
				if ferr == nil {
					_, ferr = e.pkgs.Prepare(ctx, files, pub)
				}
			}
		}
		if out, refused := publishRefused(ferr); refused {
			return out, nil
		} else if ferr != nil {
			return outcome{}, ferr
		}
	}
	return outcome{next: Checking, apply: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE runs SET input = $2, output = $3 WHERE id = $1`, r.ID, []byte(e.mask.In(ctx).JSON(r.Env.Payload)), []byte(e.mask.In(ctx).JSON(params)))
		return err
	}}, nil
}

// supersedePlaces closes the open wait of a publication asked for again with other places: what people would
// confirm is another thing now. The same places leave it, and the command finds it under way.
func (e *Engine) supersedePlaces(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, places map[string]string) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT r.envelope -> 'payload' FROM waits w JOIN runs r ON r.id = w.run_id
		WHERE r.object_id = $1 AND r.scenario LIKE '@transition/%' AND w.state = 'open' LIMIT 1`, objectID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var was transitionInput
	if err := json.Unmarshal(raw, &was); err != nil || maps.Equal(was.Places, places) {
		return err
	}
	return e.supersedeWaits(ctx, tx, objectID, "superseded: another place for the answers")
}

// supersedeTransitions closes the open waits of the object's transitions after its state changed:
// people confirmed parameters made of the old state. Part of the transaction that changed it.
func (e *Engine) supersedeTransitions(ctx context.Context, tx pgx.Tx, objectID uuid.UUID) error {
	return e.supersedeWaits(ctx, tx, objectID, "superseded: the state changed")
}

func (e *Engine) supersedeWaits(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, why string) error {
	// a wait somebody is answering right now is skipped: their answer stands, and the edit does not
	// take the wait after the object while the answer takes the object after the wait
	rows, err := tx.Query(ctx, `
		SELECT w.id, w.run_id FROM waits w JOIN runs r ON r.id = w.run_id
		WHERE r.object_id = $1 AND r.scenario LIKE '@transition/%' AND w.state = 'open'
		FOR UPDATE OF w SKIP LOCKED`, objectID)
	if err != nil {
		return err
	}
	type pending struct{ wait, run uuid.UUID }
	var ps []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.wait, &p.run); err != nil {
			rows.Close()
			return err
		}
		ps = append(ps, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range ps {
		// a run that already left the approval leaves no half of a transition behind
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := sp.Exec(ctx, `UPDATE waits SET state = 'rejected', resolved_by = 'superseded', resolved_at = now() WHERE id = $1`,
			p.wait); err != nil {
			return err
		}
		err = e.transition(ctx, sp, p.run, Approving, Recording, StatusCancelled, why, e.now(), 1)
		if errors.Is(err, errStale) {
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// waitClosedEvent tells the object's stream how the wait of a run ended, when the run leaves the
// approval: approved, rejected, expired, superseded or cancelled, and by whom.
func waitClosedEvent(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	var obj, talk *uuid.UUID
	var waitID, state, by, scenario string
	err := tx.QueryRow(ctx, `
		SELECT r.object_id, r.conversation_id, w.id::text, w.state, coalesce(w.resolved_by, ''), r.scenario
		FROM waits w JOIN runs r ON r.id = w.run_id WHERE w.run_id = $1 ORDER BY w.created_at DESC LIMIT 1`, runID).
		Scan(&obj, &talk, &waitID, &state, &by, &scenario)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && talk == nil && (obj == nil || !strings.HasPrefix(scenario, TransitionPrefix)) {
		return nil
	}
	if err != nil {
		return err
	}
	reason := state
	if by == "superseded" {
		reason, by = "superseded", ""
	}
	var to stream
	if talk != nil {
		to = stream{id: *talk, talk: true}
	} else {
		to = objectStream(*obj)
	}
	_, err = to.append(ctx, tx, "wait.closed", map[string]any{"wait_id": waitID, "run_id": runID.String(),
		"decision": reason, "by": by})
	return err
}

// Artifact is one thing a transition's action made, as the tool reports it.
type Artifact struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	System string `json:"system"`
	Ref    string `json:"ref"`
	URL    string `json:"url"`
}

// finishTransition writes what a transition's action made and moves the object to its stage, in the
// transaction that keeps the action's result.
func finishTransition(ctx context.Context, tx pgx.Tx, r runRow, result json.RawMessage, who audit.Actor) error {
	by := who.Name
	tr := r.Scn.Transition
	objectID := uuid.MustParse(r.Env.Object.ID)
	arts, err := resultArtifacts(result, tr.ResultArtifacts)
	if err != nil {
		return err
	}
	for _, a := range arts {
		if _, err := tx.Exec(ctx, `
			INSERT INTO artifacts (id, run_id, agent, object_key, system, ref, kind, title, url, stage)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
			uuid.New(), r.ID, r.Agent, r.ObjectKey, a.System, a.Ref, a.Kind, a.Title, a.URL, tr.To); err != nil {
			return err
		}
		if _, err := appendEvent(ctx, tx, objectID, "artifact", ArtifactView{System: a.System, Ref: a.Ref, RunID: r.ID.String(),
			CreatedAt: time.Now(), Kind: a.Kind, Title: a.Title, URL: a.URL, Stage: tr.To}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE objects SET stage = $2 WHERE id = $1`, objectID, tr.To); err != nil {
		return err
	}
	if _, err := appendEvent(ctx, tx, objectID, "stage", map[string]any{"from": tr.From, "to": tr.To, "by": by, "run_id": r.ID.String()}); err != nil {
		return err
	}
	return writeAudit(ctx, tx, who, audit.ObjectStage, objectID.String(), map[string]any{"from": tr.From, "to": tr.To, "run_id": r.ID})
}

// resultArtifacts reads the array of artifacts at path (".artifacts", "." for the whole answer) in a
// tool's answer. An answer without them is no error: the stage still moves.
func resultArtifacts(result json.RawMessage, path string) ([]Artifact, error) {
	if path == "" {
		return nil, nil
	}
	v := result
	for _, key := range strings.Split(strings.Trim(path, "."), ".") {
		if key == "" {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			return nil, nil
		}
		if v = m[key]; v == nil {
			return nil, nil
		}
	}
	var arts []Artifact
	if err := json.Unmarshal(v, &arts); err != nil {
		return nil, fmt.Errorf("artifacts at %s: %w", path, err)
	}
	return arts, nil
}

// initiatorOf is the initiator of a run a person starts over an object.
func initiatorOf(who audit.Actor) Initiator {
	in := Initiator{ID: who.Name}
	if who.Account != uuid.Nil {
		in.Account = who.Account.String()
	}
	return in
}
