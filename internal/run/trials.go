package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/tenant"
)

// A trial runs a scenario of a draft or of a published version on an input (spec 026): the model part alone
// (Evaluate), so there is no action, no function that changes anything and no channel in it. It is a job
// of one attempt: a repeat would spend the model again and tell nothing new.

// States of a trial.
const (
	TrialQueued  = "queued"
	TrialRunning = "running"
	TrialDone    = "done"
	TrialFailed  = "failed"
)

// Reasons of a failed trial.
const (
	TrialBadPackage  = "package"     // the draft does not load, or its name is someone else's
	TrialNoScenario  = "scenario"    // the package has no such scenario in the connection
	TrialModel       = "model"       // the model step failed
	TrialNotOwner    = "not_owner"   // the agent or the draft went to another owner while it waited
	TrialInterrupted = "interrupted" // the core stopped, or it took too long
)

const trialTimeout = 5 * time.Minute

// TrialRequest is what to try: Object names the draft, Version a published version, one of them. By
// is who asks: the creator of the draft or the owner of the agent and nobody else, for the functions read with
// the accesses this account entered, and the answer shows what they read. Event is a trial of an event of a
// webhook: nobody asks, and the result is for the owner alone.
type TrialRequest struct {
	Object, Version      uuid.UUID
	Connection, Scenario string
	// Case is the case of the evaluation set the input is of, "" – of none.
	Case  string
	Input json.RawMessage
	By    uuid.UUID
	Event bool
	// Origin is why it is started, EventID the event the input was read from, Prepare the preparation it is of,
	// InputAt when the input came, zero – now.
	Origin, Prepare string
	EventID         uuid.UUID
	// RunID is the run that keeps the event when it came by /v1/hooks.
	RunID   uuid.UUID
	InputAt time.Time
	// files is the digest of the draft it is started on, "" – known when it starts.
	files string
}

// Trial is a trial as people read it.
type Trial struct {
	ID         uuid.UUID       `json:"id"`
	Object     *uuid.UUID      `json:"object,omitempty"`
	Version    *uuid.UUID      `json:"version_id,omitempty"`
	Connection string          `json:"connection"`
	Scenario   string          `json:"scenario"`
	Case       string          `json:"case,omitempty"`
	Input      json.RawMessage `json:"input"`
	By         *uuid.UUID      `json:"by"`
	State      string          `json:"state"`
	// Digest is of the files of the draft the trial went on (DraftDigest): another one now means the draft has
	// changed since. "" for a version, and until the trial starts.
	Digest string      `json:"digest,omitempty"`
	Reason string      `json:"reason,omitempty"`
	Detail string      `json:"detail,omitempty"`
	Answer string      `json:"answer,omitempty"`
	Result *EvalResult `json:"result,omitempty"`
	// Origin is why it was started (OriginEvent and the rest), EventID the event its input was read from.
	Origin     string     `json:"origin,omitempty"`
	EventID    *uuid.UUID `json:"event_id,omitempty"`
	InputAt    *time.Time `json:"input_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ErrTrialNotOwner means the trial is asked by someone else than the one whose accesses it reads with.
var ErrTrialNotOwner = errors.New("only the owner of the agent tries it: a trial reads other systems with their accesses")

// ErrNoTrial means there is no such trial.
var ErrNoTrial = errors.New("no such trial")

// StartTrial queues a trial in tx. It counts as a start of a run (runs.start) of the creator of the draft or
// of the owner of the agent: a refusal is an *entitlement.Denied, and nothing is queued.
func (e *Engine) StartTrial(ctx context.Context, tx pgx.Tx, r TrialRequest) (uuid.UUID, error) {
	if (r.Object == uuid.Nil) == (r.Version == uuid.Nil) {
		return uuid.Nil, errors.New("a trial goes on a draft or on a version, one of them")
	}
	if !json.Valid(r.Input) {
		return uuid.Nil, errors.New("the input of a trial is not JSON")
	}
	if (r.By == uuid.Nil) != r.Event {
		return uuid.Nil, errors.New("a trial is asked by a person or by an event of a webhook, one of them")
	}
	var denied *entitlement.Denied
	var err error
	if r.Version != uuid.Nil {
		var agent string
		var owner uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT v.agent, a.owner_id FROM agent_versions v JOIN agents a ON a.name = v.agent AND a.org_id = v.org_id
			WHERE v.id = $1 AND v.org_id = charter_org()`, r.Version).Scan(&agent, &owner); errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNoVersion
		} else if err != nil {
			return uuid.Nil, err
		}
		if !r.Event && r.By != owner {
			return uuid.Nil, ErrTrialNotOwner
		}
		denied, err = e.startAllowed(ctx, tx, agent)
	} else {
		s := entitlement.Subject{Object: r.Object}
		err := tx.QueryRow(ctx, `SELECT o.org_id, coalesce(o.created_account, '00000000-0000-0000-0000-000000000000'),
			       EXISTS (SELECT 1 FROM organization_members m WHERE m.account_id = o.created_account AND m.org_id = o.org_id AND m.role = 'admin')
			FROM objects o WHERE o.id = $1 AND o.org_id = charter_org()`, r.Object).Scan(&s.Org, &s.Account, &s.Admin)
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrObjectNotFound
		}
		if err != nil {
			return uuid.Nil, err
		}
		if s.Account == uuid.Nil || !r.Event && r.By != s.Account {
			return uuid.Nil, ErrTrialNotOwner
		}
		denied, err = e.startAllowedAs(ctx, tx, s)
		if err != nil {
			return uuid.Nil, err
		}
	}
	if err != nil {
		return uuid.Nil, err
	}
	if denied != nil {
		return uuid.Nil, denied
	}
	input := e.keptInput(ctx, r.Input)
	switch {
	case r.Origin != "":
	case r.Event:
		r.Origin = OriginEvent
	case r.Case != "":
		r.Origin = OriginCase
	default:
		r.Origin = OriginAsked
	}
	if r.InputAt.IsZero() {
		r.InputAt = e.now()
	}
	id := uuid.New()
	if _, err := tx.Exec(ctx, `INSERT INTO trials (id, object_id, version_id, connection, scenario, input, by_account, case_id, origin, event_id, prepare_id,
			input_digest, input_at, digest, run_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		id, orNull(r.Object), orNull(r.Version), r.Connection, r.Scenario, input, orNull(r.By), r.Case, r.Origin, orNull(r.EventID), r.Prepare,
		inputDigest(input), r.InputAt, r.files, orNull(r.RunID)); err != nil {
		return uuid.Nil, err
	}
	_, err = e.client.InsertTx(ctx, tx, trialArgs{Trial: id, Org: tenant.Org(ctx)}, nil)
	return id, err
}

func orNull(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// GetTrial reads a trial. One that runs longer than a trial may was cut with its core.
func (e *Engine) GetTrial(ctx context.Context, id uuid.UUID) (Trial, error) {
	t := Trial{ID: id}
	var result []byte
	var started *time.Time
	err := e.pool.QueryRow(ctx, `SELECT object_id, version_id, connection, scenario, case_id, input, by_account, digest, state, reason, detail, answer, result,
			origin, event_id, input_at, created_at, started_at, finished_at FROM trials WHERE id = $1 AND org_id = charter_org()`, id).
		Scan(&t.Object, &t.Version, &t.Connection, &t.Scenario, &t.Case, &t.Input, &t.By, &t.Digest, &t.State, &t.Reason, &t.Detail, &t.Answer, &result, &t.Origin, &t.EventID, &t.InputAt, &t.CreatedAt, &started, &t.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNoTrial
	}
	if err != nil {
		return t, err
	}
	if t.State == TrialRunning && started != nil && e.now().Sub(*started) > trialTimeout+time.Minute {
		t.State, t.Reason = TrialFailed, TrialInterrupted
	}
	if result != nil {
		t.Result = &EvalResult{}
		return t, json.Unmarshal(result, t.Result)
	}
	return t, nil
}

// TrialOf is GetTrial for account: ErrNoTrial when the accesses the trial reads with are not its own – the
// creator of the draft, or the owner of the agent.
func (e *Engine) TrialOf(ctx context.Context, id, account uuid.UUID) (Trial, error) {
	var owns bool
	err := e.pool.QueryRow(ctx, `SELECT $2 = coalesce(o.created_account, a.owner_id, '00000000-0000-0000-0000-000000000000') FROM trials t
		LEFT JOIN objects o ON o.id = t.object_id LEFT JOIN agent_versions v ON v.id = t.version_id
		LEFT JOIN agents a ON a.name = v.agent AND a.org_id = v.org_id
		WHERE t.id = $1 AND t.org_id = charter_org()`, id, account).Scan(&owns)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!owns || account == uuid.Nil) {
		return Trial{}, ErrNoTrial
	}
	if err != nil {
		return Trial{}, err
	}
	return e.GetTrial(ctx, id)
}

type trialArgs struct {
	Trial uuid.UUID `json:"trial"`
	Org   uuid.UUID `json:"org"`
}

func (trialArgs) Kind() string                 { return "charter_trial" }
func (trialArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

type trialWorker struct {
	river.WorkerDefaults[trialArgs]
	e *Engine
}

func (*trialWorker) Timeout(*river.Job[trialArgs]) time.Duration { return trialTimeout }

// trialFailure is a trial that ended without an evaluation, for people.
type trialFailure struct{ reason, detail string }

func (f *trialFailure) Error() string { return f.reason + ": " + f.detail }

func (wk *trialWorker) Work(ctx context.Context, job *river.Job[trialArgs]) error {
	e := wk.e
	ctx = tenant.With(ctx, tenant.JobOrg(job.Args.Org))
	var r TrialRequest
	var object, version, by *uuid.UUID
	err := e.pool.QueryRow(ctx, `UPDATE trials SET state = 'running', started_at = now() WHERE id = $1 AND state = 'queued'
		RETURNING object_id, version_id, connection, scenario, input, by_account`, job.Args.Trial).Scan(&object, &version, &r.Connection, &r.Scenario, &r.Input, &by)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // gone with its draft
	}
	if err != nil {
		return err
	}
	if object != nil {
		r.Object = *object
	}
	if version != nil {
		r.Version = *version
	}
	if by != nil {
		r.By = *by
	}
	r.Event = by == nil
	res, answer, place, err := e.try(ctx, job.Args.Trial, r)
	state, reason, detail := TrialDone, "", ""
	var failure *trialFailure
	switch {
	case errors.As(err, &failure):
		state, reason, detail = TrialFailed, failure.reason, failure.detail
	case err != nil && ctx.Err() != nil:
		state, reason = TrialFailed, TrialInterrupted
	case err != nil:
		e.log.Error("trial", "trial", job.Args.Trial, "err", err)
		state, reason = TrialFailed, TrialModel
	}
	var result any
	if err == nil {
		raw, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if e.mask != nil {
			raw, answer = e.mask.In(ctx).JSON(raw), e.mask.In(ctx).String(answer)
		}
		result = json.RawMessage(raw)
	}
	if e.mask != nil {
		detail = e.mask.In(ctx).String(detail)
	}
	// the end is written even when the time of the trial is over
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepWriteTimeout)
	defer cancel()
	_, err = e.pool.Exec(wctx, `UPDATE trials SET state = $2, reason = $3, detail = $4, answer = $5, result = $6, finished_at = now() WHERE id = $1`,
		job.Args.Trial, state, reason, detail, answer, result)
	if err == nil && r.Event && state == TrialDone {
		e.tellTrial(wctx, r, res, answer, place)
	}
	return err
}

// tellTrial posts what the agent would do on an event of its draft to the channel its creator proved, or the
// owner of the agent it changes did. Best effort: the trial keeps its answer whatever the channel says.
func (e *Engine) tellTrial(ctx context.Context, r TrialRequest, res EvalResult, answer string, p trialPlace) {
	if p.channel == "" || r.Object == uuid.Nil {
		return
	}
	to, err := confirmedPlace(ctx, e.pool, Holder{Object: r.Object}, p.channel)
	if err == nil && to == nil {
		link, lerr := linkOf(ctx, e.pool, r.Object)
		if err = lerr; err == nil && link != nil {
			to, err = confirmedPlace(ctx, e.pool, Holder{Agent: link.Agent}, p.channel)
		}
	}
	if err != nil {
		e.log.Error("trial: where to tell its end", "object", r.Object, "err", err)
		return
	}
	if to == nil {
		return
	}
	text := "Trial of " + p.agent + ", a draft: nothing was changed.\n\n"
	switch {
	case res.Problem != "":
		text += "The answer did not pass the checks: " + res.Problem
	default:
		text += answer
		for _, a := range append(res.Midway, res.Actions...) {
			text += "\n\nWould call " + a.Function + " with " + string(a.Args)
		}
	}
	if e.mask != nil {
		text = e.mask.In(ctx).String(text)
	}
	if _, err := e.post(ctx, driver.Message{Agent: p.agent, Connection: r.Connection, Target: *to, Text: escapeMentions(text)}); err != nil {
		e.log.Warn("trial: its end not told", "object", r.Object, "err", err)
	}
}

// trialPlace is where the end of a trial of an event is told: the shadow channel of the connection.
type trialPlace struct{ agent, channel string }

// try evaluates the scenario of the package the trial goes on and renders its answer.
func (e *Engine) try(ctx context.Context, id uuid.UUID, r TrialRequest) (EvalResult, string, trialPlace, error) {
	var place trialPlace
	var res EvalResult
	p, owner, err := e.trialPackage(ctx, id, r)
	if err != nil {
		return res, "", place, err
	}
	if !r.Event && r.By != owner {
		return res, "", place, &trialFailure{TrialNotOwner, ErrTrialNotOwner.Error()} // handed over while it waited
	}
	agent := p.name
	c, ok := p.Connections[r.Connection]
	scn, there := p.Scenarios[r.Scenario]
	if !ok || !there || !c.enables(r.Scenario) {
		return res, "", place, &trialFailure{TrialNoScenario, fmt.Sprintf("connection %s has no scenario %s", r.Connection, r.Scenario)}
	}
	place = trialPlace{agent: agent, channel: c.Channels["shadow"]}
	input := r.Input
	var schema json.RawMessage
	if p.Object != nil {
		schema = json.RawMessage(p.Object.Schema)
	}
	if scn.Object != nil {
		// a scenario over an object gets the event beside the object; in a trial the object is a new one
		stage := ""
		if p.Object != nil && len(p.Object.Stages) > 0 {
			stage = p.Object.Stages[0].ID
		}
		if input, err = json.Marshal(map[string]any{"object": ObjectInput{Stage: stage, State: map[string]any{}, Missing: []string{}}, "event": r.Input}); err != nil {
			return res, "", place, err
		}
	}
	opts := EvalOptions{ObjectSchema: schema, Version: "trial:" + id.String(), area: &catalogArea{org: tenant.Org(ctx), owners: []uuid.UUID{owner}}, Systems: p.Systems}
	if r.Object != uuid.Nil {
		opts.TrialOwner, opts.TrialObject = owner.String(), r.Object.String()
	}
	if res, err = e.Evaluate(ctx, agent, scn, &c, nil, input, opts); err != nil {
		if ctx.Err() != nil {
			return res, "", place, err
		}
		return res, "", place, &trialFailure{TrialModel, err.Error()}
	}
	if res.Input != nil {
		input = res.Input
	}
	if res.Problem != "" || res.Unasked {
		return res, "", place, nil // the answer did not pass the checks: a run would not send it
	}
	params, _ := runContext(scn, &c)
	now := e.now()
	m := e.answer(runRow{ID: id, Agent: agent, Version: p.version, Scenario: r.Scenario, Connection: r.Connection, Scn: scn, Input: input, Output: res.Output,
		Params: params, StartedAt: &now})
	return res, answerText(m.Text, res.Output), place, nil
}

type trialPackage struct {
	Package
	name, version string
}

// trialPackage is the package of a trial with whom it reads for: the creator of the draft, or the owner of
// the agent.
func (e *Engine) trialPackage(ctx context.Context, id uuid.UUID, r TrialRequest) (trialPackage, uuid.UUID, error) {
	var out trialPackage
	var owner uuid.UUID
	if r.Version != uuid.Nil {
		if err := e.pool.QueryRow(ctx, `SELECT v.agent, v.version, a.owner_id FROM agent_versions v JOIN agents a ON a.name = v.agent AND a.org_id = v.org_id
			WHERE v.id = $1`, r.Version).Scan(&out.name, &out.version, &owner); err != nil {
			return out, owner, err
		}
		var err error
		out.Package, err = packageOf(ctx, e.pool, r.Version)
		return out, owner, err
	}
	d, err := e.draftPackage(ctx, r.Object, true)
	if err != nil {
		return out, owner, err
	}
	if _, err := e.pool.Exec(ctx, `UPDATE trials SET digest = $2 WHERE id = $1`, id, filesDigest(d.files)); err != nil {
		return out, owner, err
	}
	return d.trialPackage, d.creator, nil
}

type draftPackage struct {
	trialPackage
	files   []PublishFile
	stored  json.RawMessage
	creator uuid.UUID
	// published is the agent the draft changes, "" – one that is not published.
	published string
	// same: it changes nothing in the version of that agent that works.
	same bool
}

// draftPackage compiles the draft of an object as it is now; one that does not make a package is a
// *trialFailure.
func (e *Engine) draftPackage(ctx context.Context, object uuid.UUID, skills bool) (draftPackage, error) {
	var out draftPackage
	bad := func(err error) error {
		var pe *PublishError
		if errors.As(err, &pe) {
			return &trialFailure{TrialBadPackage, pe.Error()}
		}
		return err
	}
	if e.pkgs == nil {
		return out, &trialFailure{TrialBadPackage, ErrPublishOff.Error()}
	}
	o, err := e.loadObject(ctx, e.pool, object.String(), false)
	if err != nil {
		return out, err
	}
	w, err := e.workOf(ctx, e.pool, o.ID)
	if err != nil {
		return out, err
	}
	pub := Publication{ObjectAgent: o.Agent, ObjectID: o.ID, Owner: o.CreatedAccount}
	if w.link != nil {
		pub.Base, pub.BaseAgent, pub.BaseFiles, out.published = w.link.Base, w.link.Agent, w.base, w.link.Agent
		if out.same, err = e.sameAsWorks(ctx, w, changesOf(o)); err != nil {
			return out, err
		}
	}
	out.creator = o.CreatedAccount
	if out.creator == uuid.Nil {
		return out, &trialFailure{TrialBadPackage, "the draft has no account of its creator"}
	}
	d, err := e.DraftPackage(ctx, object.String())
	if err != nil {
		return out, bad(err)
	}
	out.files = d.Files
	stored, err := e.pkgs.Compiled(ctx, d.Files, pub, skills)
	if err != nil {
		return out, bad(err)
	}
	out.stored = stored
	if err := json.Unmarshal(stored, &out.Package); err != nil {
		return out, err
	}
	var head struct {
		Agent struct {
			Metadata struct{ Name, Version string } `json:"metadata"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(stored, &head); err != nil {
		return out, err
	}
	out.name, out.version = head.Agent.Metadata.Name, head.Agent.Metadata.Version
	return out, nil
}

// DraftDigest is the digest of the package the draft makes now, as Trial.Digest has it.
func (e *Engine) DraftDigest(ctx context.Context, object string) (string, error) {
	d, err := e.DraftPackage(ctx, object)
	if err != nil {
		return "", err
	}
	return filesDigest(d.Files), nil
}

func filesDigest(files []PublishFile) string {
	files = slices.DeleteFunc(slices.Clone(files), func(f PublishFile) bool { return f.Deleted })
	slices.SortFunc(files, func(a, b PublishFile) int { return strings.Compare(a.Path, b.Path) })
	h := sha256.New()
	for _, f := range files {
		_, _ = fmt.Fprintf(h, "%d:%s%d:%s", len(f.Path), f.Path, len(f.Content), f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}
