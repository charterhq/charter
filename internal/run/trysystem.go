package run

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/object"
)

// ErrNoTrials means the installation tries no drafts.
var ErrNoTrials = errors.New("this core does not try drafts")

// SystemTried is what a trial of a system of a draft came to, for the person who connected it.
type SystemTried struct {
	// Tried is the trial as internal/trial tells it: a state, and an outcome for each call; no value of the system.
	Tried json.RawMessage
	// Fix is the scenario over the object that writes the description of the system, when it may start now.
	Fix *SystemFix
}

// SystemFix is a scenario to start over the object on its revision.
type SystemFix struct {
	Scenario string `json:"scenario"`
	Label    string `json:"label"`
	Rev      int64  `json:"rev"`
	// To is the transition whose preparation goes on after the scenario: POST /v1/objects/{id}/prepare with first.
	To string `json:"to,omitempty"`
}

// TrySystem tries a system the draft of the object describes, on the connection its owner has just made.
func (e *Engine) TrySystem(ctx context.Context, by audit.Actor, objectID uuid.UUID, agent, system string) (SystemTried, error) {
	if e.trials == nil {
		return SystemTried{}, ErrNoTrials
	}
	raw, err := e.trials.System(ctx, objectID.String(), system)
	if err != nil {
		return SystemTried{}, err
	}
	var it struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(raw, &it)
	out := SystemTried{Tried: raw}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if err := audit.Write(ctx, tx, by.Entry(audit.AccessChecked, "system:"+agent+"/"+system, map[string]any{"tried": true, "state": it.State, "draft": objectID})); err != nil {
			return err
		}
		var err error
		out.Fix, err = e.systemFix(ctx, tx, objectID)
		return err
	})
	return out, err
}

// systemFix finds the scenario by the mark of the field it writes (x-charter-check: systems): the core knows no names of
// the scenarios of an agent that writes agents.
func (e *Engine) systemFix(ctx context.Context, tx pgx.Tx, objectID uuid.UUID) (*SystemFix, error) {
	o, err := e.loadObject(ctx, tx, objectID.String(), false)
	if err != nil || o.frozen() {
		return nil, err
	}
	i := slices.IndexFunc(o.Fields, func(f object.Field) bool { return f.Check == object.CheckSystems })
	if i < 0 {
		return nil, nil
	}
	cc, err := e.checkContext(ctx, tx, o)
	if err != nil {
		return nil, err
	}
	for _, a := range o.Spec.Actions {
		if slices.Contains(a.Writes, o.Fields[i].Name) && !cc.running[a.Scenario] && len(actionProblems(o, a, cc)) == 0 {
			tr, _ := o.prepared("")
			return &SystemFix{Scenario: a.Scenario, Label: a.Label, Rev: o.Rev, To: tr.To}, nil
		}
	}
	return nil, nil
}
