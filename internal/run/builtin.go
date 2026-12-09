package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/object"
)

// A built-in action is one the core performs itself, named with "@". @publish turns the files of an
// object into a version of the agent they describe, in this installation: an agent that writes
// packages (a builder) and a person who may publish confirm it like any transition. The core checks
// the files when the person asks, again before the wait opens and once more before it writes; the
// version, its artifact and the stage of the object are written in one transaction.

// PublishFile is one file of a package published from an object.
type PublishFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// PublishParams are the parameters of @publish: the files of the package.
type PublishParams struct {
	Files []PublishFile `json:"files"`
}

// PublishSummary is what a publication will do, for the people who confirm it.
type PublishSummary struct {
	Agent       string              `json:"agent"`
	Version     string              `json:"version"`
	New         bool                `json:"new"`
	Overwrites  string              `json:"overwrites,omitempty"` // the agent whose current version came from elsewhere
	Connections []PublishConnection `json:"connections"`
	Launches    []string            `json:"launches"`
	Tools       []PublishTool       `json:"tools"`
	Identities  []string            `json:"identities"`
	ModelClass  string              `json:"model_class"`
	// Skills are the skills of the package: folders of it or of a skill source at a tag.
	Skills []SkillInfo `json:"skills"`
	// Warnings are what the installation says of the tools of the package: they do not stop it.
	Warnings []string `json:"warnings"`
}

// PublishConnection is a connection of a published package and the status it gets.
type PublishConnection struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// PublishTool is a tool a published agent may call and its functions.
type PublishTool struct {
	Tool      string   `json:"tool"`
	Functions []string `json:"functions"`
}

// PublishError is a refusal of a publication with a code clients tell apart: invalid, too_large,
// version_changed, schema_changed, active_connection, identity_taken, self_target, tool_key, name_taken.
type PublishError struct {
	Code     string
	Msg      string
	Problems []string
}

func (e *PublishError) Error() string {
	if len(e.Problems) > 0 {
		return e.Code + ": " + e.Msg + ": " + strings.Join(e.Problems, "; ")
	}
	return e.Code + ": " + e.Msg
}

// Packages publishes packages made of an object's files. The implementation lives outside the engine
// (internal/publish), which loads packages with the code that loads them from Git.
type Packages interface {
	// Check says whether the files load as a package, without the registry.
	Check(files []PublishFile) error
	// Prepare checks the files and what the registry holds now, without writing, and says what the
	// publication will do. objectAgent is the agent of the object: it may not publish over itself.
	Prepare(ctx context.Context, files []PublishFile, objectAgent string, objectID uuid.UUID) (PublishSummary, error)
	// Publish writes the version in tx; the result is the answer of the action with its artifacts.
	Publish(ctx context.Context, tx pgx.Tx, files []PublishFile, objectID uuid.UUID, by string) (json.RawMessage, error)
	// MayPublish says whether by may publish over the agent the files name: anyone for a new agent,
	// the platform, or an owner of the object the current version came from.
	MayPublish(ctx context.Context, files []PublishFile, by string, platform bool) error
}

// ErrPublishOff means the installation has no publishing of packages from objects.
var ErrPublishOff = errors.New("this core does not publish packages from objects")

// publishFiles reads the files of @publish parameters.
func publishFiles(params json.RawMessage) ([]PublishFile, error) {
	var p PublishParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &PublishError{Code: "invalid", Msg: "the parameters of @publish are not {\"files\": [{path, content}]}: " + err.Error()}
	}
	return p.Files, nil
}

// checkPublishCommand renders the parameters on the revision of the command and checks them: a person
// learns at once what keeps the package from being published.
func (e *Engine) checkPublishCommand(ctx context.Context, o objectRow, tr TransitionView, by string) error {
	if e.pkgs == nil {
		return ErrPublishOff
	}
	params, err := object.Params(TransitionPrefix+tr.To, tr.Params, object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title,
		Rev: o.Rev, Attrs: o.Attrs, State: o.State, From: tr.From, To: tr.To, Initiator: by})
	if err != nil {
		return &PublishError{Code: "invalid", Msg: "transition parameters: " + err.Error()}
	}
	files, err := publishFiles(params)
	if err != nil {
		return err
	}
	_, err = e.pkgs.Prepare(ctx, files, o.Agent, o.ID)
	return err
}

// publishRefused ends a run whose publication the registry refuses: people fix the files and start
// the transition again.
func publishRefused(err error) (outcome, bool) {
	var pe *PublishError
	if errors.As(err, &pe) || errors.Is(err, ErrPublishOff) {
		return outcome{next: Recording, status: StatusFailed, errText: err.Error()}, true
	}
	return outcome{}, false
}

// executePublish performs @publish with the approved files. It calls nothing outside the database,
// so it needs no mark before the call: the version, its artifact and the stage are written by apply
// in one transaction, and a repeated step publishes the same files again, which changes nothing.
func (e *Engine) executePublish(ctx context.Context, r runRow, w *stepWriter) (outcome, error) {
	if e.pkgs == nil {
		return outcome{next: Recording, status: StatusFailed, errText: ErrPublishOff.Error()}, nil
	}
	d, ok, err := e.loadDraft(ctx, r.ID)
	if err != nil {
		return outcome{}, err
	}
	if !ok {
		return outcome{next: Recording, status: StatusFailed, errText: "@publish runs only after people confirm it"}, nil
	}
	files, err := publishFiles(d.Action)
	if err != nil {
		out, _ := publishRefused(err)
		return out, nil
	}
	objectID := uuid.MustParse(r.Env.Object.ID)
	now, err := e.pkgs.Prepare(ctx, files, r.Agent, objectID)
	if out, refused := publishRefused(err); refused {
		return out, nil
	} else if err != nil {
		return outcome{}, err
	}
	var seen *PublishSummary
	if err := e.pool.QueryRow(ctx, `SELECT summary FROM drafts WHERE id = $1`, d.ID).Scan(&seen); err != nil {
		return outcome{}, err
	}
	if seen != nil && seen.New && !now.New {
		return outcome{next: Recording, status: StatusFailed, errText: (&PublishError{Code: "name_taken",
			Msg: "agent " + now.Agent + " appeared after the publication was confirmed: confirm it again"}).Error()}, nil
	}
	w.start(ctx, kindAction, "action", ActionPublish, time.Time{}, fmt.Sprintf("%s %s, %d files", now.Agent, now.Version, len(files)))
	sum, _ := json.Marshal(now)
	w.end(ctx, kindAction, "action", ActionPublish, stepOK, "", time.Time{}, string(sum))
	return outcome{next: Responding, apply: func(ctx context.Context, tx pgx.Tx) error {
		res, err := e.pkgs.Publish(ctx, tx, files, objectID, d.By)
		if err != nil {
			return err // rolled back; the repeated step checks again and refuses with the reason
		}
		if _, err := tx.Exec(ctx, `UPDATE drafts SET result = $2, called_at = coalesce(called_at, now()) WHERE id = $1`, d.ID, []byte(e.mask.JSON(res))); err != nil {
			return err
		}
		if err := actionOutcome(ctx, tx, r); err != nil {
			return err // the result the package names for the transition, as for any action
		}
		return finishTransition(ctx, tx, r, res, d.By)
	}}, nil
}

// publishSummary is what people see in the wait of @publish.
func (e *Engine) publishSummary(ctx context.Context, r runRow, args json.RawMessage) (*PublishSummary, error) {
	if r.Scn.Action != ActionPublish || e.pkgs == nil {
		return nil, nil
	}
	files, err := publishFiles(args)
	if err != nil {
		return nil, err
	}
	s, err := e.pkgs.Prepare(ctx, files, r.Agent, uuid.MustParse(r.Env.Object.ID))
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// CheckPublisher says whether by may confirm the wait: for a wait of @publish only a publisher, and
// over an existing agent only the platform or an owner of the object its current version came from.
// Other waits pass.
func (e *Engine) CheckPublisher(ctx context.Context, waitID, by string, publisher, platform bool) error {
	action, builtin, err := e.waitAction(ctx, waitID)
	if err != nil || builtin != ActionPublish {
		return err
	}
	if !publisher {
		return &PublishError{Code: "not_publisher", Msg: by + " may not publish packages in this installation"}
	}
	if e.pkgs == nil {
		return ErrPublishOff
	}
	files, err := publishFiles(action)
	if err != nil {
		return err
	}
	return e.pkgs.MayPublish(ctx, files, by, platform)
}

// waitAction is the action of the draft a wait answers and the action of its scenario; an unknown
// wait gives neither, and the resolve says what is wrong with it.
func (e *Engine) waitAction(ctx context.Context, waitID string) (json.RawMessage, string, error) {
	var action json.RawMessage
	var builtin string
	err := e.pool.QueryRow(ctx, `
		SELECT d.action, coalesce(v.package -> 'scenarios' -> r.scenario ->> 'action', '')
		FROM waits w JOIN drafts d ON d.id = w.draft_id JOIN runs r ON r.id = w.run_id
		JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE w.id::text = $1`, waitID).Scan(&action, &builtin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	return action, builtin, err
}

func (e *Engine) waitBuiltin(ctx context.Context, waitID string) (string, error) {
	_, builtin, err := e.waitAction(ctx, waitID)
	return builtin, err
}

// fieldChecks checks the fields a change touched that the schema marks with x-charter-check: a
// package field must load as a package. Without a publisher nothing checks packages.
func (e *Engine) fieldChecks(fields []object.Field, state map[string]any, changed []string) []string {
	if e.pkgs == nil {
		return nil
	}
	touched := map[string]bool{}
	for _, c := range changed {
		f, _, _ := strings.Cut(c, "/")
		touched[f] = true
	}
	var ps []string
	for _, f := range fields {
		if f.Check != object.CheckPackage || !touched[f.Name] {
			continue
		}
		b, _ := json.Marshal(state[f.Name])
		var files []PublishFile
		_ = json.Unmarshal(b, &files)
		if len(files) == 0 {
			continue // an emptied package is no package to check
		}
		if err := e.pkgs.Check(files); err != nil {
			ps = append(ps, f.Name+": "+err.Error())
		}
	}
	return ps
}
