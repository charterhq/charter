package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/object"
)

// A built-in action is one the core performs itself, named with "@". @publish turns the files of an
// object into a version of the agent they describe, in this installation: an agent that writes
// packages (a builder) and the creator of the object or the platform confirm it like any transition.
// A new agent belongs to the creator of the object; an existing one takes a version from its owner
// or the platform only. The core checks
// the files when the person asks, again before the wait opens and once more before it writes; the
// version, its artifact and the stage of the object are written in one transaction.

// PublishFile is one file of a package published from an object.
type PublishFile = draft.File

// PublishParams are the parameters of @publish: the files of the package.
type PublishParams struct {
	Files []PublishFile `json:"files"`
	// Base is the version the files change, for the draft of a published agent; the core writes it, so
	// what people confirm says what it stands on. Empty – the files are the whole package.
	Base string `json:"base,omitempty"`
	// Places are the channels of the answers of a new agent in shadow, by connection, as the person chose them
	// with the command; the core writes them, a package names none.
	Places map[string]string `json:"places,omitempty"`
}

// PublishSummary is what a publication will do, for the people who confirm it.
type PublishSummary struct {
	Agent   string `json:"agent"`
	Version string `json:"version"`
	New     bool   `json:"new"`
	// Connections are how each connection runs once it is published: declared, effective, pending.
	Connections []ConnectionState `json:"connections"`
	Launches    []string          `json:"launches"`
	Tools       []PublishTool     `json:"tools"`
	Identities  []string          `json:"identities"`
	ModelClass  string            `json:"model_class"`
	// Skills are the skills of the package: folders of it or of a skill source at a tag.
	Skills []SkillInfo `json:"skills"`
	// Warnings are what the installation says of the tools of the package: they do not stop it.
	Warnings []string `json:"warnings"`
	// Functions are the package scripts: what code runs and from where.
	Functions []PublishFunction `json:"functions"`
	// Integrations are what the agent will read through the accesses of its owner, with samples of the
	// owner's data; only in the summary of a wait of a publication from an object (spec 019).
	Integrations []PublishIntegration `json:"integrations,omitempty"`
	// Schedules, Systems and Places say in words what Launches, Tools and Connections say in names; only in the
	// summary of a wait.
	Schedules []PublishSchedule `json:"schedules,omitempty"`
	Systems   []PublishSystem   `json:"systems,omitempty"`
	Places    []PublishPlace    `json:"places,omitempty"`
	// Access is who will see the agent in the chat of the UI.
	Access *WebAccess `json:"access,omitempty"`
	// Stored is the package as the publication would keep it; people do not see it.
	Stored json.RawMessage `json:"-"`
}

// PublishIntegration is an integration of a publication as people confirm it: the rights built from its
// operations, who will see what it reads, and samples – "is this your data?".
type PublishIntegration struct {
	// Kind is system for one the package describes by requests; "" – an integration with scripts.
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name"`
	Title  string `json:"title"`
	Origin string `json:"origin"`
	// Domain is the registered domain of the address the owner entered.
	Domain    string          `json:"domain"`
	Rights    []PublishRight  `json:"rights"`
	VisibleTo []string        `json:"visible_to"`
	Samples   []PublishSample `json:"samples"`
	// Expect are the schemas the package expects of the answers of its canaries, by function: with the
	// shapes of the samples they are what the canaries of the published version compare with.
	Expect map[string]json.RawMessage `json:"expect,omitempty"`
}

// PublishRight is a line of what the agent may read: the facts (host, path) and the label of the package.
type PublishRight struct {
	Host  string `json:"host"`
	Path  string `json:"path"`
	Text  string `json:"text"`
	Label string `json:"label,omitempty"`
}

// PublishSample is the answer of a canary on the owner's access: its first elements, masked, cut to a size.
type PublishSample struct {
	Function string          `json:"function"`
	Data     string          `json:"data"`
	Cut      bool            `json:"cut,omitempty"`
	Shape    json.RawMessage `json:"shape,omitempty"`
	// Missing are the fields the system did not give, Records how many there are; nil – no list of records.
	Missing []string `json:"missing,omitempty"`
	Records *int     `json:"records,omitempty"`
}

// PublishFunction is a package script of a publication.
type PublishFunction struct {
	Name    string `json:"name"`
	Skill   string `json:"skill,omitempty"`
	Path    string `json:"path"`
	Commit  string `json:"commit,omitempty"`
	Digest  string `json:"digest"`
	Runtime string `json:"runtime"`
	// Pools are the pools that run the scripts of the agent and whether a runner of the runtime is there.
	Pools     []PublishPool     `json:"pools"`
	Endpoints []PublishEndpoint `json:"endpoints"`
	// OwnFiles: the script is the package's own file, not a skill source's at a commit.
	OwnFiles bool `json:"own_files"`
	// Visible: the model is offered the function; Reason says why not (endpoint_unknown).
	Visible bool   `json:"visible"`
	Reason  string `json:"reason"`
	// Note says what reading through the endpoints means; empty without endpoints.
	Note string `json:"note"`
	// Refs are the arguments that take an answer the run read by reference (spec 017): it reaches the
	// script whole, and a script with endpoints could carry it out in a request.
	Refs []string `json:"refs,omitempty"`
}

// PublishPool is a pool of runners of a script: Runner is ready, missing, or unknown on a replica without
// a runner listener.
type PublishPool struct {
	Name   string `json:"name"`
	Runner string `json:"runner"`
}

// PublishEndpoint is an HTTP endpoint a package script reads through the core, as the registry has it.
// Origin is empty when the registry does not know the endpoint.
type PublishEndpoint struct {
	Name     string   `json:"name"`
	Origin   string   `json:"origin"`
	Prefixes []string `json:"prefixes"`
	Methods  []string `json:"methods"`
	Secret   string   `json:"secret"`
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
// version_changed, schema_changed, active_connection, identity_taken, self_target, tool_key, name_taken,
// not_publisher, base_changed, conflict, no_changes, other_agent; of opening a draft: source_git, no_files,
// builder_off.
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

// Is makes a refusal of a chat driver.ErrNotYours: the channel tells whoever pressed where to answer.
func (e *PublishError) Is(target error) bool {
	return target == driver.ErrNotYours && e.Code == "chat_refused"
}

// Publication is for whom a package of an object is checked or written.
type Publication struct {
	// ObjectAgent is the agent of the object: it may not publish over itself.
	ObjectAgent string
	ObjectID    uuid.UUID
	// Owner is the account a new agent goes to, and whose own agent may take the version: the creator
	// of the object, else who confirmed. uuid.Nil is not known yet (a draft without an account before
	// it is confirmed): the owner of an existing name is not checked then, the confirmation checks it.
	Owner uuid.UUID
	// Platform publishes over any agent.
	Platform bool
	// Base is the version the files were made on and BaseFiles its files, when the object is the draft of
	// BaseAgent: the version is written only while it is still the current one.
	Base      uuid.UUID
	BaseAgent string
	BaseFiles []PublishFile
	// Drafted are the files as the draft has them, when the places of the command are written over them.
	Drafted []PublishFile
	// Settings: the version is made in the settings of BaseAgent, not from an object.
	Settings bool
	// By is who confirmed, for the version and the audit.
	By        string
	ByAccount uuid.UUID
	// Run is the run of ObjectAgent that publishes for By, Source its channel (the audit).
	Run    uuid.UUID
	Source audit.Source
}

// Packages publishes packages made of an object's files. The implementation lives outside the engine
// (internal/publish), which loads packages with the code that loads them from Git.
type Packages interface {
	// Check says whether the files load as a package and, for an owner (uuid.Nil: none), whether the
	// name they give is free or the owner's: an agent that writes packages learns it before anyone
	// confirms the publication.
	Check(ctx context.Context, files []PublishFile, owner uuid.UUID) error
	// Prepare checks the files and what the registry holds now, without writing, and says what the
	// publication will do.
	Prepare(ctx context.Context, files []PublishFile, p Publication) (PublishSummary, error)
	// Compiled is the package the files make, as a publication would store it, for a trial of a draft. The
	// name is free or the owner's: a trial reads with the accesses of the agent it is named as.
	// Without skills those of skill sources are left out, and no git is read: enough to read an event.
	Compiled(ctx context.Context, files []PublishFile, p Publication, skills bool) (json.RawMessage, error)
	// Accesses are the states of the accesses to the integrations of a compiled package, by integration:
	// no_access, needs_consent, refused, ok.
	Accesses(ctx context.Context, agent string, owner uuid.UUID, stored json.RawMessage) (map[string]string, error)
	// Ready fetches what the version takes from elsewhere and gives the publication itself: it writes the version in
	// the transaction it gets and may be done again when that did not go through. Its result is the answer of the
	// action with its artifacts.
	Ready(ctx context.Context, files []PublishFile, p Publication) (func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error), error)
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
func (e *Engine) checkPublishCommand(ctx context.Context, o objectRow, tr TransitionView, places map[string]string, by string) error {
	if e.pkgs == nil {
		return ErrPublishOff
	}
	params, err := object.Params(TransitionPrefix+tr.To, tr.Params, object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title,
		Rev: o.Rev, Attrs: o.Attrs, State: o.State, From: tr.From, To: tr.To, Initiator: by})
	if err != nil {
		return &PublishError{Code: "invalid", Msg: "transition parameters: " + err.Error()}
	}
	if len(places) > 0 {
		if params, err = e.withBase(ctx, o.ID, params, places); err != nil {
			return err
		}
	}
	files, pub, err := e.confirmed(ctx, params, Publication{ObjectAgent: o.Agent, ObjectID: o.ID, Owner: o.CreatedAccount}, false)
	if err != nil {
		return err
	}
	if _, err = e.pkgs.Prepare(ctx, files, pub); err != nil || e.trials == nil {
		return err
	}
	return e.trials.Ready(ctx, files, pub)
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
	objectID := uuid.MustParse(r.Env.Object.ID)
	pub, err := e.publication(ctx, r.Agent, objectID, &d)
	if err != nil {
		return outcome{}, err
	}
	files, pub, err := e.confirmed(ctx, d.Action, pub, true)
	if out, refused := publishRefused(err); refused {
		return out, nil
	} else if err != nil {
		return outcome{}, err
	}
	pub.Run, pub.Source = r.ID, runSource(r)
	now, err := e.pkgs.Prepare(ctx, files, pub)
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
	// the skills come from a git server: not in the transaction that keeps the step
	publish, err := e.pkgs.Ready(ctx, files, pub)
	if out, refused := publishRefused(err); refused {
		return out, nil
	} else if err != nil {
		return outcome{}, err
	}
	w.start(ctx, kindAction, "action", ActionPublish, time.Time{}, fmt.Sprintf("%s %s, %d files", now.Agent, now.Version, len(files)))
	sum, _ := json.Marshal(now)
	w.end(ctx, kindAction, "action", ActionPublish, stepOK, "", time.Time{}, string(sum))
	return outcome{next: Responding, apply: func(ctx context.Context, tx pgx.Tx) error {
		res, err := publish(ctx, tx)
		if err != nil {
			return err // rolled back; the repeated step checks again and refuses with the reason
		}
		drafted := files
		if pub.Drafted != nil {
			drafted = pub.Drafted // the place is of the command: the draft has no change to take it back
		}
		if err := e.linkPublished(ctx, tx, objectID, res, drafted, d.By); err != nil {
			return err
		}
		if err := e.handWebhooks(ctx, tx, objectID, res); err != nil {
			return err
		}
		if err := e.handSystems(ctx, tx, objectID, res); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE drafts SET result = $2, called_at = coalesce(called_at, now()) WHERE id = $1`, d.ID, []byte(e.mask.In(ctx).JSON(res))); err != nil {
			return err
		}
		if seen != nil && len(seen.Integrations) > 0 {
			// the shapes people confirmed are what the canaries of the version compare with
			if err := keepCanaries(ctx, tx, now.Agent, now.Version, seen.Integrations); err != nil {
				return err
			}
		}
		if err := actionOutcome(ctx, tx, r); err != nil {
			return err // the result the package names for the transition, as for any action
		}
		return finishTransition(ctx, tx, r, res, d.approver(r))
	}}, nil
}

// publishSummary is what people see in the wait of @publish.
func (e *Engine) publishSummary(ctx context.Context, r runRow, args json.RawMessage) (*PublishSummary, error) {
	if r.Scn.Action != ActionPublish || e.pkgs == nil {
		return nil, nil
	}
	pub, err := e.publication(ctx, r.Agent, uuid.MustParse(r.Env.Object.ID), nil)
	if err != nil {
		return nil, err
	}
	files, pub, err := e.confirmed(ctx, args, pub, true)
	if err != nil {
		return nil, err
	}
	s, err := e.pkgs.Prepare(ctx, files, pub)
	if err != nil {
		return nil, err
	}
	// samples only here, once per wait: they call the systems of the owner
	if e.trials != nil {
		if s.Integrations, err = e.trials.Samples(ctx, files, pub); err != nil {
			return nil, err
		}
	}
	if err := e.tellPublication(ctx, &s, pub); err != nil {
		return nil, err
	}
	return &s, nil
}

// publication is for whom the package of an object is published: the creator of the object owns a
// new agent; without one (a draft before accounts, an object from a chat) who confirmed it does, and
// for a platform token that is the service account. d is the confirmed draft, nil before it.
func (e *Engine) publication(ctx context.Context, agent string, objectID uuid.UUID, d *draftRow) (Publication, error) {
	p := Publication{ObjectAgent: agent, ObjectID: objectID}
	var created *uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT created_account FROM objects WHERE id = $1`, objectID).Scan(&created); err != nil {
		return p, err
	}
	if created != nil {
		p.Owner = *created
	}
	if d != nil {
		p.By, p.Platform = d.By, d.ApprovedPlatform
		if d.ApprovedAccount != nil {
			p.ByAccount = *d.ApprovedAccount
		}
		if p.Owner == uuid.Nil {
			p.Owner = p.ByAccount
		}
	}
	return p, nil
}

// CheckPublish says whether account may confirm the wait of @publish: the platform, or a person
// with a role on an object that has a creator (the approvers of the package decide the role). A
// draft without a creator is confirmed by the platform only. The name is checked for the owner the
// agent would have: a new name, or an agent of that owner; the platform publishes over any agent.
// Other waits pass.
func (e *Engine) CheckPublish(ctx context.Context, waitID string, account uuid.UUID, platform, person bool) error {
	w, err := e.waitAction(ctx, waitID)
	if err != nil || w.builtin != ActionPublish {
		return err
	}
	if !person && !platform {
		// a token with an owner publishes through POST /v1/packages, it does not confirm a draft
		return &PublishError{Code: "not_publisher", Msg: "a token confirms a publication only as the platform"}
	}
	if e.pkgs == nil {
		return ErrPublishOff
	}
	if w.created == nil && !platform {
		return &PublishError{Code: "not_publisher", Msg: "the draft has no account of its creator: the platform confirms its publication"}
	}
	p := Publication{ObjectAgent: w.agent, ObjectID: w.object, Owner: account, Platform: platform}
	if w.created != nil {
		p.Owner = *w.created
	}
	files, p, err := e.confirmed(ctx, w.action, p, true)
	if err != nil {
		return err
	}
	_, err = e.pkgs.Prepare(ctx, files, p)
	return err
}

// waitDraft is what a wait answers: the action of its draft, the built-in action of its scenario,
// the agent and the object of the run and the creator of the object.
type waitDraft struct {
	action  json.RawMessage
	builtin string
	agent   string
	object  uuid.UUID
	created *uuid.UUID
}

// waitAction reads the draft a wait answers; an unknown wait gives nothing, and the resolve says
// what is wrong with it.
func (e *Engine) waitAction(ctx context.Context, waitID string) (waitDraft, error) {
	var w waitDraft
	var object *uuid.UUID
	err := e.pool.QueryRow(ctx, `
		SELECT d.action, coalesce(v.package -> 'scenarios' -> r.scenario ->> 'action', ''), r.agent, r.object_id, o.created_account
		FROM waits w JOIN drafts d ON d.id = w.draft_id JOIN runs r ON r.id = w.run_id
		JOIN agent_versions v ON v.id = r.agent_version_id
		LEFT JOIN objects o ON o.id = r.object_id
		WHERE w.id::text = $1`, waitID).Scan(&w.action, &w.builtin, &w.agent, &object, &w.created)
	if errors.Is(err, pgx.ErrNoRows) {
		return waitDraft{}, nil
	}
	if object != nil {
		w.object = *object
	}
	return w, err
}

func (e *Engine) waitBuiltin(ctx context.Context, waitID string) (string, error) {
	w, err := e.waitAction(ctx, waitID)
	return w.builtin, err
}

// systemChecks reads the systems among the files of the fields marked with x-charter-check: systems. Whoever writes a
// file learns what is wrong with it at once, and not when the package is put together of it.
func systemChecks(fields []object.Field, state map[string]any, touched map[string]bool) []string {
	var ps []string
	for _, f := range fields {
		if f.Check != object.CheckSystems || !touched[f.Name] {
			continue
		}
		b, _ := json.Marshal(state[f.Name])
		var files []struct {
			Path, Content string
			Deleted       bool
		}
		_ = json.Unmarshal(b, &files)
		for _, x := range files {
			name, ok := integration.OwnSystemOf(x.Path)
			if !ok || x.Deleted {
				continue
			}
			_, problems := integration.ParseOwnSystem(name, []byte(x.Content))
			for _, w := range problems {
				ps = append(ps, f.Name+": "+x.Path+": "+w)
			}
		}
	}
	return ps
}

// brought is what of the problems of a package a change brought itself. A published agent may have some from before: a
// later release checks more than the one it was published with. They keep it from being published (AgentDraft.Problems),
// not from being changed: else nobody could change anything in it, nor mend them one by one. was is the package before.
func (e *Engine) brought(ctx context.Context, err error, was []PublishFile, owner uuid.UUID) error {
	var now, before *PublishError
	if len(was) == 0 || !errors.As(err, &now) || len(now.Problems) == 0 || !errors.As(e.pkgs.Check(ctx, was, owner), &before) {
		return err
	}
	left := slices.DeleteFunc(slices.Clone(now.Problems), func(p string) bool { return slices.Contains(before.Problems, p) })
	if len(left) == 0 {
		return nil
	}
	return &PublishError{Code: now.Code, Msg: now.Msg, Problems: left}
}

// fieldChecks checks the fields a change touched that the schema marks with x-charter-check: a
// package field must load as a package, under a name free or of owner (the creator of the object).
// With the object (o, nil in an evaluation) the package is the draft its @publish takes on the new state –
// the field and what the template joins to it, such as an integration in its own field. Without a
// publisher nothing checks packages.
func (e *Engine) fieldChecks(ctx context.Context, fields []object.Field, state map[string]any, changed []string, owner uuid.UUID, o *objectRow) []string {
	touched := map[string]bool{}
	for _, c := range changed {
		f, _, _ := strings.Cut(c, "/")
		touched[f] = true
	}
	ps := systemChecks(fields, state, touched)
	if e.pkgs == nil {
		return ps
	}
	// the draft of a publication on the new state, and whether the change moved it: a field the template
	// joins to the package (an integration in its own field) changes the package too
	var whole, was []PublishFile
	moved := false
	if o != nil {
		next := *o
		next.State = state
		if d, err := draftFiles(next); err == nil {
			before, _ := draftFiles(*o)
			a, _ := json.Marshal(before)
			b, _ := json.Marshal(d)
			moved = string(a) != string(b)
			// the draft of a published agent is checked whole: its changes over the files of the base
			w, err := e.workOf(ctx, e.pool, o.ID)
			if err == nil {
				whole, err = w.whole(d)
			}
			if err == nil && w.link != nil {
				was, err = w.whole(before)
			}
			if err != nil {
				return []string{"the draft: " + err.Error()}
			}
		}
	}
	for _, f := range fields {
		if f.Check != object.CheckPackage || !touched[f.Name] && !moved {
			continue
		}
		b, _ := json.Marshal(state[f.Name])
		var files []PublishFile
		_ = json.Unmarshal(b, &files)
		if len(files) == 0 {
			continue // an emptied package is no package to check
		}
		if len(whole) > 0 {
			files = whole
		}
		if err := e.pkgs.Check(ctx, files, owner); err != nil {
			if err = e.brought(ctx, err, was, owner); err != nil {
				ps = append(ps, f.Name+": "+err.Error())
			}
		}
	}
	return ps
}
