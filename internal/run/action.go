package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/render"
)

// actionArgs returns the arguments of the scenario action from the output. With action_input the
// arguments are that field; a missing or null field means the model proposes no action this time.
// The fields of action_render are drawn by their templates over the result and go in as strings.
func (e *Engine) actionArgs(r runRow) (json.RawMessage, bool, error) {
	args := r.Output
	if r.Scn.ActionInput != "" {
		var o map[string]json.RawMessage
		if json.Unmarshal(r.Output, &o) != nil {
			return nil, false, nil
		}
		v, ok := o[r.Scn.ActionInput]
		if !ok || string(v) == "null" {
			return nil, false, nil
		}
		args = v
	}
	if len(r.Scn.ActionRender) == 0 && (r.Step == nil || len(r.Step.From) == 0) {
		return args, true, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return nil, false, fmt.Errorf("action_render draws fields of the action arguments, they are not an object")
	}
	names := make([]string, 0, len(r.Scn.ActionRender))
	for f := range r.Scn.ActionRender {
		names = append(names, f)
	}
	sort.Strings(names)
	rr := e.renderRun(r, "")
	rr.Steps = r.marksFor()
	for _, f := range names {
		text, err := render.Output(r.Scn.ActionRender[f], rr, r.Input, r.Output)
		if err != nil {
			return nil, false, fmt.Errorf("action_render %s: %w", f, err)
		}
		v, _ := json.Marshal(text)
		fields[f] = v
	}
	if r.Step != nil {
		for arg, ref := range r.Step.From { // whatever the model wrote there, it is not its to say
			step, field, _ := strings.Cut(ref, ".")
			fields[arg], _ = json.Marshal(valueMark(r.ID, step, field))
		}
	}
	b, err := json.Marshal(fields)
	return b, true, err
}

// draftRow is the action of a run: what was proposed, who decided, what the action returned.
type draftRow struct {
	ID     uuid.UUID
	Action json.RawMessage
	Result json.RawMessage
	By     string
	// ApprovedKind is who approved: a person, a token of the core (system) or nobody yet.
	ApprovedKind string
	// ApprovedAccount is the account that approved, nil without one; ApprovedPlatform says it
	// approved as the platform.
	ApprovedAccount  *uuid.UUID
	ApprovedPlatform bool
	Approval         bool // false: the scenario acts without approval
	// Access is the connection of the owner the action goes by, Bound what was decided about it.
	Access      *string
	Bound       integration.Change
	Fingerprint string
	CalledAt    *time.Time // the action call started; set before the call, never cleared after it ran
}

// Kinds of who approved a draft (drafts.approved_kind).
const (
	approvedByPerson = "person"
	approvedBySystem = "system"
)

func (e *Engine) loadDraft(ctx context.Context, runID uuid.UUID) (draftRow, bool, error) {
	return e.draftBy(ctx, `d.run_id = $1 AND (d.step IS NULL OR d.step NOT LIKE '`+loopStep+`%') ORDER BY d.created_at DESC LIMIT 1`, runID)
}

// stepDraft is the action of the run, of the step it is narrowed to (runRow.only).
func (e *Engine) stepDraft(ctx context.Context, r runRow) (draftRow, bool, error) {
	if r.Draft != uuid.Nil {
		return e.draftBy(ctx, `d.id = $1`, r.Draft)
	}
	return e.loadDraft(ctx, r.ID)
}

func (e *Engine) draftBy(ctx context.Context, where string, id uuid.UUID) (draftRow, bool, error) {
	var d draftRow
	err := e.pool.QueryRow(ctx, `
		SELECT d.id, coalesce(d.sent, d.action), d.result, d.approved_by, d.approved_kind, d.approved_account, d.approved_platform,
		       EXISTS (SELECT 1 FROM waits w WHERE w.draft_id = d.id), d.called_at,
		       d.access_id::text, coalesce(d.bound, '{}'), d.fingerprint
		FROM drafts d WHERE `+where, id).
		Scan(&d.ID, &d.Action, &d.Result, &d.By, &d.ApprovedKind, &d.ApprovedAccount, &d.ApprovedPlatform, &d.Approval, &d.CalledAt, &d.Access, &d.Bound, &d.Fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, nil
	}
	return d, err == nil, err
}

// actionPart is the action the run made as a call in its answer; nothing when it made none.
func (e *Engine) actionPart(ctx context.Context, r runRow) ([]Part, error) {
	if r.Scn.listed() {
		return e.listParts(ctx, r)
	}
	d, ok, err := e.loadDraft(ctx, r.ID)
	if err != nil || !ok || d.CalledAt == nil {
		return nil, err
	}
	p := Part{Type: "tool-call", ID: "action-" + d.ID.String(), Tool: r.Scn.Action, State: "output-available"}
	p.Input, _ = capJSON(d.Action, partLimit)
	p.Output, p.Truncated = capJSON(d.Result, partLimit)
	return []Part{p}, nil
}

// actionData is what a template sees as .action.
func actionData(d draftRow, state, by string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"input": d.Action, "result": d.Result, "state": state, "by": by})
	return b
}

// openText gives the object or the list an action answered with as text: an MCP server without
// structured content sends its JSON as a string, and the templates, the reference and the artifacts of
// the result read its fields. Any other text stays as it is.
func openText(res json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(res, &text) != nil {
		return res
	}
	if t := strings.TrimSpace(text); t != "" && (t[0] == '{' || t[0] == '[') && json.Valid([]byte(t)) {
		return json.RawMessage(t)
	}
	return res
}

// outcome is the message after an act scenario: with an approval the answer was already shown with
// the buttons, so people get the outcome (block done or rejected); without one, the answer itself
// with .action filled in.
func (e *Engine) outcomeMessage(ctx context.Context, r runRow) (driver.Message, []string, bool, error) {
	if r.Scn.listed() {
		single, err := e.singleEnd(ctx, r)
		if err != nil {
			return driver.Message{}, nil, false, err
		}
		if !single { // one action that was made or refused by a person tells of itself as it always did
			m, parts, err := e.listMessage(ctx, r)
			return m, parts, err == nil, err
		}
	}
	d, ok, err := e.loadDraft(ctx, r.ID)
	if err != nil || !ok {
		return driver.Message{}, nil, false, err
	}
	m := driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey,
		Identities: r.Identities, Target: r.target(), Data: r.Output}
	rr := e.renderRun(r, StatusOK)
	if !d.Approval {
		if r.Scn.Template != "" {
			if parts, _, err := render.Parts(r.Scn.Template, "", rr, r.Input, r.Output, actionData(d, "done", "")); err == nil {
				m.Text = strings.Join(parts, "\n\n")
				return m, parts, true, nil
			}
		}
		m.Text = answerText("", r.Output)
		return m, nil, true, nil
	}
	state, block := "done", render.DoneBlock
	var resolvedBy string
	_ = e.pool.QueryRow(ctx, `SELECT resolved_by FROM waits WHERE draft_id = $1 ORDER BY created_at DESC LIMIT 1`, d.ID).Scan(&resolvedBy)
	if r.Status == StatusCancelled {
		state, block = "rejected", render.RejectedBlock
	}
	if r.Scn.Template != "" {
		if parts, ok, err := render.Parts(r.Scn.Template, block, rr, r.Input, r.Output, actionData(d, state, resolvedBy)); err != nil {
			e.log.Warn("outcome template failed", "run_id", r.ID, "block", block, "err", err)
		} else if ok {
			m.Text = strings.Join(parts, "\n\n")
			return m, parts, true, nil
		}
	}
	switch {
	case state == "done":
		m.Text = fmt.Sprintf("**%s**: done (`%s`).", r.Agent, r.Scn.Action)
	case resolvedBy != "":
		m.Text = fmt.Sprintf("**%s**: rejected by @%s, nothing was done.", r.Agent, resolvedBy)
	default:
		m.Text = fmt.Sprintf("**%s**: %s, nothing was done.", r.Agent, strings.TrimPrefix(r.Error, validationPrefix))
	}
	return m, nil, true, nil
}

// supersede closes a pending approval of an earlier turn of the conversation: the newer message
// changes the request, the old draft must not be approved any more. The old run ends quietly.
func (e *Engine) supersede(ctx context.Context, r runRow, mySeq int64) error {
	rows, err := e.pool.Query(ctx, `
		SELECT w.id, w.run_id FROM waits w
		JOIN conversation_messages m ON m.run_id = w.run_id AND m.role = 'user'
		WHERE m.agent = $1 AND m.connection = $2 AND m.conversation = $3 AND m.seq < $4
		  AND w.state = 'open' AND w.kind = 'approval'`, r.Agent, r.Connection, r.Env.Conversation.ID, mySeq)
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
	for _, p := range ps {
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE waits SET state = 'rejected', resolved_by = 'superseded', resolved_at = now()
			WHERE id = $1 AND state = 'open'`, p.wait)
		if err == nil && tag.RowsAffected() == 1 {
			err = rejectRest(ctx, tx, p.run)
		}
		if err == nil && tag.RowsAffected() == 1 {
			err = e.transition(ctx, tx, p.run, Approving, Recording, StatusCancelled, "superseded by a newer message", e.now(), 1)
		}
		if err != nil && !errors.Is(err, errStale) {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// approver is who acts once the draft is approved: the agent of run r for the one who approved it
// (the account, if any), by the channel of the run. Journals show the name of who approved.
func (d draftRow) approver(r runRow) audit.Actor {
	a := audit.Actor{Name: d.By, Kind: audit.KindAgent, Agent: r.Agent, Run: r.ID, Source: runSource(r)}
	if d.ApprovedAccount != nil {
		a.OnBehalf = *d.ApprovedAccount
	}
	return a
}

// runSource is the kind of channel a run came by, for the audit.
func runSource(r runRow) audit.Source {
	switch r.Env.Trigger.Type {
	case "schedule":
		return audit.SourceSchedule
	case TriggerObject:
		return audit.SourceUI
	case "message":
		if r.Env.Trigger.Source == ReceiverWeb {
			return audit.SourceUI
		}
		return audit.SourceChat
	}
	return audit.SourceAPI
}
