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
}

// stale says whether a field the scenario reads changed after rev other than by a run over the object.
func stale(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, objectID uuid.UUID, rev int64, reads []string) (bool, error) {
	var s bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM object_fields f LEFT JOIN runs r ON r.id = f.run_id
		               WHERE f.object_id = $1 AND f.rev > $2
		                 AND (cardinality($3::text[]) = 0 OR split_part(f.path, '/', 1) = ANY($3))
		                 AND (r.id IS NULL OR coalesce(r.envelope -> 'trigger' ->> 'type', '') <> 'object'))`,
		objectID, rev, reads).Scan(&s)
	return s, err
}

// StartObjectRun starts a scenario over the object on revision rev for a person with a role on it.
func (e *Engine) StartObjectRun(ctx context.Context, objectID, scenario string, rev int64, by string) (string, error) {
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
	if !slices.ContainsFunc(o.Spec.Actions, func(a ObjectAction) bool { return a.Scenario == scenario }) {
		return "", fmt.Errorf("%s: %w", scenario, ErrNoAction)
	}
	if rev != o.Rev {
		return "", fmt.Errorf("revision %d, current %d: %w", rev, o.Rev, ErrRevConflict)
	}
	if o.frozen() {
		return "", ErrFrozen
	}
	pkg, err := e.current(ctx, o.Agent)
	if err != nil {
		return "", err
	}
	conn, ok := pkg.Connections[o.Connection]
	if !ok {
		return "", fmt.Errorf("%s/%s: %w", o.Agent, o.Connection, ErrNoConnection)
	}
	if !slices.Contains(conn.Scenarios, scenario) {
		return "", fmt.Errorf("%s in %s: %w", scenario, o.Connection, ErrNotEnabled)
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE object_id = $1 AND scenario = $2 AND state <> 'done')`,
		o.ID, scenario).Scan(&busy); err != nil {
		return "", err
	}
	if busy {
		return "", ErrActionBusy
	}
	var versionID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`,
		o.Agent).Scan(&versionID); err != nil {
		return "", err
	}
	payload, _ := json.Marshal(objectRunInput{Rev: rev})
	env := Envelope{Trigger: Trigger{Type: TriggerObject, Source: scenario}, Connection: o.Connection,
		Object: Object{Key: o.Key, ID: o.ID.String()}, Initiator: Initiator{ID: by}, ReceivedAt: e.now(), Payload: payload}
	env.Trace = telemetry.New("")
	envJSON, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	id := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, object_key, state, received_at, object_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		id, versionID, o.Agent, scenario, o.Connection, envJSON, o.Key, Accepted, env.ReceivedAt, o.ID); err != nil {
		return "", err
	}
	if err := audit(ctx, tx, by, "object.run", o.ID.String(), map[string]any{"scenario": scenario, "rev": rev, "run_id": id}); err != nil {
		return "", err
	}
	if err := runEvent(ctx, tx, o.ID, id, "", scenario, "accepted", "", ""); err != nil {
		return "", err
	}
	if _, err := e.client.InsertTx(ctx, tx, stepArgs{RunID: id.String()}, nil); err != nil {
		return "", err
	}
	return id.String(), tx.Commit(ctx)
}

// objectRunInput builds the input of a run started over an object: the object with the fields the
// scenario reads.
func (e *Engine) objectRunInput(ctx context.Context, r runRow) (json.RawMessage, error) {
	obj, err := e.objectInput(ctx, r.Env.Object.ID)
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
	return json.Marshal(map[string]any{"object": obj})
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

// transitionProblems renders the checks of a transition over the object: one problem a line.
func transitionProblems(o objectRow, tr TransitionView, ran map[string]int64) []string {
	if tr.Checks == "" {
		return nil
	}
	out, err := object.RenderView("checks "+tr.To, tr.Checks, object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title,
		Rev: o.Rev, Attrs: o.Attrs, State: o.State, From: tr.From, To: tr.To, Ran: ran})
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
