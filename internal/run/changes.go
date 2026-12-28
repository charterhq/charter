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

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/tools"
)

// Outcomes of a change of a system (tool_changes.outcome); "" – about to go, nobody knows yet.
const (
	ChangeDone    = "done"
	ChangeUnknown = "unknown"
	ChangeRefused = "refused"
	ChangeNotSent = "not_sent"
)

var (
	// errMarked: another attempt has marked the change already: what became of it is not known here.
	errMarked = errors.New("the change was marked by another attempt")
	// errChangedSince: what was approved, or let go without asking, is not what would go now.
	errChangedSince = errors.New("changed since it was decided")
)

// changeNeed is the need of the action of a run that goes by a connection of the owner; nil – it goes the
// way it went before connections.
type changeNeed tools.ActionNeed

func (n *changeNeed) access() *string {
	if n == nil {
		return nil
	}
	return &n.Change.Access
}

func (n *changeNeed) bound() []byte {
	if n == nil {
		return nil
	}
	b, _ := json.Marshal(n.Change)
	return b
}

func (n *changeNeed) change() *integration.Change {
	if n == nil {
		return nil
	}
	return &n.Change
}

// systemActions is the tools port that knows the actions that go by a connection of an owner.
type systemActions interface {
	ActionNeed(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage) (*tools.ActionNeed, error)
}

// actionNeed asks what the action of a run needs, by the arguments of its answer; stop – the run ends with out.
func (e *Engine) actionNeed(ctx context.Context, r runRow) (need *changeNeed, out outcome, stop bool, err error) {
	args, ok, err := e.actionArgs(r)
	if err != nil || !ok {
		return nil, outcome{}, false, nil // said where the arguments are used
	}
	return e.needOf(ctx, r, args)
}

func (e *Engine) needOf(ctx context.Context, r runRow, args json.RawMessage) (*changeNeed, outcome, bool, error) {
	p, ok := e.drv.Tools.(systemActions)
	if !ok || r.Scn.Action == "" || strings.HasPrefix(r.Scn.Action, "@") {
		return nil, outcome{}, false, nil
	}
	n, err := p.ActionNeed(ctx, e.toolScope(r, driver.ViaAction), r.Scn.Action, args)
	switch {
	case errors.Is(err, driver.ErrDenied):
		return nil, notDone(err), true, nil
	case err != nil:
		return nil, outcome{}, false, err
	}
	return (*changeNeed)(n), outcome{}, false, nil
}

func notDone(err error) outcome {
	return outcome{next: Recording, status: StatusFailed, errText: "not done: " + err.Error()}
}

// approval is how the action of the run is approved: what the package says, else the defaults of a change the
// owner wants to see.
func (r runRow) approval() Approval {
	if r.Scn.Approval != nil {
		return *r.Scn.Approval
	}
	return Approval{}
}

// executeChange carries out the action of a run that goes by a connection of the owner; done is false for any
// other. The change leaves at most once: beforeSend marks it in the transaction that checks the rights of that
// moment, and whoever finds the mark does not call.
func (e *Engine) executeChange(ctx context.Context, r runRow, w *stepWriter) (out outcome, done bool, err error) {
	if r.Scn.Action == "" || strings.HasPrefix(r.Scn.Action, "@") {
		return outcome{}, false, nil
	}
	if _, ok := e.drv.Tools.(systemActions); !ok {
		return outcome{}, false, nil
	}
	d, has, err := e.stepDraft(ctx, r)
	if err != nil {
		return outcome{}, false, err
	}
	// the mark comes before everything: an agent stopped after its change left has made it all the same
	if has && d.Access != nil && d.CalledAt != nil {
		return e.unknownChange(ctx, r, d, "the previous attempt was interrupted"), true, nil
	}
	if out, off, err := e.suspended(ctx, r, " before the action", true); err != nil || off {
		return out, true, err
	}
	args := d.Action
	if !has {
		var ok bool
		if args, ok, err = e.actionArgs(r); err != nil || !ok {
			return outcome{}, false, nil
		}
	}
	need, out, stop, err := e.needOf(ctx, r, args)
	if stop || err != nil {
		return out, true, err
	}
	approved := d.ApprovedKind == approvedByPerson
	switch {
	case need == nil && (!has || d.Access == nil):
		return outcome{}, false, nil
	case need == nil:
		return notDone(fmt.Errorf("%w: the connection is not there any more", errChangedSince)), true, nil
	case has && d.ApprovedKind != "" && d.Access == nil:
		// approved while it went another way: that word was not about the key of the owner
		return notDone(fmt.Errorf("%w: it goes by the connection of the owner now", errChangedSince)), true, nil
	case approved && !need.Change.SameAs(d.Bound):
		return notDone(fmt.Errorf("%w: the key, the address, the function or who gets it is another", errChangedSince)), true, nil
	case !approved && (need.Person || r.Scn.Approval != nil):
		return notDone(fmt.Errorf("%w: a person has to look at it first", errChangedSince)), true, nil
	}
	if !has {
		fp, err := Fingerprint(args)
		if err != nil {
			return outcome{}, true, err
		}
		// one id for every attempt of the run: two of them at once make one draft and one change
		d = draftRow{ID: uuid.NewSHA1(r.ID, []byte("change")), Action: args, Access: need.access(), Bound: need.Change, Fingerprint: fp}
		if _, err := e.pool.Exec(ctx, `INSERT INTO drafts (id, run_id, action, fingerprint, initiator, access_id, bound) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO NOTHING`, d.ID, r.ID, []byte(e.mask.In(ctx).JSON(args)), fp, r.Env.Initiator.ID, need.access(), need.bound()); err != nil {
			return outcome{}, true, err
		}
	}
	if err := e.acting(ctx, r); err != nil {
		return outcome{}, true, err
	}
	// once marked, the change is not cut by a core that stops; before the mark it is not begun
	step := ctx
	ctx, finished := driver.Finish(ctx, 0)
	defer finished()
	w.start(ctx, kindAction, "action", r.Scn.Action, time.Time{}, string(d.Action))
	end := func(out outcome) (outcome, bool, error) {
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, out.errText, time.Time{}, out.errText)
		return out, true, nil
	}
	marked := false
	scope := e.toolScope(r, driver.ViaAction)
	scope.Approved = approved
	scope.BeforeSend = func(ctx context.Context, raw json.RawMessage) error {
		if driver.HandingOver(step) {
			return fmt.Errorf("%w: %w", driver.ErrNotSent, driver.ErrHandover)
		}
		var ch integration.Change
		if err := json.Unmarshal(raw, &ch); err != nil {
			return err
		}
		err := e.beforeSend(ctx, r, d, ch, approved)
		marked = err == nil
		return err
	}
	res, err := e.drv.Tools.Call(driver.AtMostOnce(ctx), scope, r.Scn.Action, args)
	res = openText(e.mask.In(ctx).JSON(res))
	switch {
	case errors.Is(err, errMarked):
		return end(e.unknownChange(ctx, r, d, "another attempt was sending it"))
	case err != nil && !marked:
		// nothing left: a refusal is final, anything else is tried again
		if errors.Is(err, driver.ErrDenied) || errors.Is(err, driver.ErrNotConnected) || errors.Is(err, errChangedSince) {
			return end(notDone(err))
		}
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, err.Error(), time.Time{}, err.Error())
		return outcome{}, true, err
	case errors.Is(err, driver.ErrRefused):
		// it went and the system said no: nothing was done, and the same is not sent again
		e.settle(ctx, r, d, ChangeRefused)
		return end(notDone(err))
	case errors.Is(err, driver.ErrNotSent):
		// only this attempt takes its own mark away
		w.end(ctx, kindAction, "action", r.Scn.Action, stepFailed, err.Error(), time.Time{}, err.Error())
		if uerr := e.unmark(ctx, d); uerr != nil {
			return outcome{}, true, uerr
		}
		return outcome{}, true, err
	case err != nil:
		return end(e.unknownChange(ctx, r, d, strings.TrimPrefix(fromError(err, driver.ErrOutcomeUnknown), driver.ErrOutcomeUnknown.Error()+": ")))
	case !marked:
		e.log.Error("a change of a system was made without a mark", "run_id", r.ID, "action", r.Scn.Action)
		return end(e.unknownChange(ctx, r, d, "it was not marked before it went"))
	}
	w.end(ctx, kindAction, "action", r.Scn.Action, stepOK, "", time.Time{}, string(res))
	e.changeEvent(ctx, r, need.Change, d, ChangeDone)
	return outcome{next: Responding, apply: func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tool_changes SET outcome = $2, finished_at = now() WHERE draft_id = $1`, d.ID, ChangeDone); err != nil {
			return err
		}
		return e.keepAction(ctx, tx, r, d, res)
	}}, true, nil
}

// beforeSend is the last word before a change leaves: under one set of locks it looks at the rights of now, marks
// the draft and writes what is about to happen. Whoever stops the agent or the system, takes the connection back,
// gives the agent away or enters another key takes one of these locks: they come before the change or after it.
func (e *Engine) beforeSend(ctx context.Context, r runRow, d draftRow, ch integration.Change, approved bool) error {
	// the resolver of organizations may go to the network: not under locks
	if off, err := e.held(ctx, e.pool, r.Agent, r.Connection, true); err != nil {
		return fmt.Errorf("%w: %w", driver.ErrNotSent, err)
	} else if off != "" {
		return fmt.Errorf("%w: agent switched off: %s", errChangedSince, off)
	}
	changed := func(what string) error { return fmt.Errorf("%w: %s", errChangedSince, what) }
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		var org uuid.UUID
		var state, slug string
		if err := tx.QueryRow(ctx, `SELECT id, state, slug FROM organizations WHERE id = charter_org() FOR SHARE`).Scan(&org, &state, &slug); err != nil {
			return err
		}
		if state == "stopped" {
			return changed("the organization is stopped")
		}
		var owner uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT owner_id FROM agents WHERE name = $1 AND org_id = $2 FOR SHARE`, r.Agent, org).Scan(&owner); err != nil {
			return err
		}
		if off, err := switchedOff(ctx, tx, r.Agent, r.Connection, true); err != nil {
			return err
		} else if off != "" {
			return changed("agent switched off: " + off)
		}
		if r.Env.Shadow {
			return changed("the run is in shadow")
		}
		if lost, err := grantLost(ctx, tx, r.Agent, r.Connection, false); err != nil {
			return err
		} else if lost {
			return changed("the connection is no longer live")
		}
		y, may, err := e.systemNow(ctx, tx, r, ch.System)
		if err != nil {
			return err
		}
		if y == nil {
			return changed("the installation has no system " + ch.System + " any more")
		}
		f, known := y.Functions[ch.Function]
		if !known && y.Takes(ch.Function) {
			f, known = integration.SystemFunction{Effect: integration.EffectChange, Listed: true}, true // the agreement below says what it is
		}
		if ok, _ := y.Open(f); !known || !ok || !y.OpenTo(slug) || f.Effect != integration.EffectChange {
			return changed("the installation closed the function")
		}
		var stopped bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_stops WHERE system = $1 AND (org IS NULL AND NOT $3 OR org = $2))`, ch.System, org, y.OfOrg()).Scan(&stopped); err != nil {
			return err
		}
		if stopped {
			return changed(y.Title + " is stopped")
		}
		if y.Catalogued() {
			w, err := integration.SwitchesNow(ctx, tx, ch.System, owner)
			if err != nil {
				return err
			}
			switch w.Off(y, ch.Function, f.Effect) {
			case "":
			case integration.OffOrganization:
				return changed("an administrator closed " + ch.System + "." + ch.Function + " for the organization")
			default:
				return changed("the owner switched " + ch.System + "." + ch.Function + " off for all their agents")
			}
		}
		var holder uuid.UUID
		var address, connState string
		var rev int
		var a *integration.Agreed
		err = tx.QueryRow(ctx, `SELECT owner_account, address, state, key_rev, functions -> $2 FROM system_connections WHERE id = $1 AND agent = $3 FOR SHARE`,
			ch.Access, ch.Function, r.Agent).Scan(&holder, &address, &connState, &rev, &a)
		if errors.Is(err, pgx.ErrNoRows) {
			return changed("the connection is not there any more")
		}
		if err != nil {
			return err
		}
		switch {
		case connState != integration.ConnectionOK:
			return changed("the connection does not work any more")
		case holder != owner:
			return changed("the agent has another owner")
		case approved && (d.ApprovedAccount == nil || *d.ApprovedAccount != owner):
			return changed("who approved it is not the owner any more")
		case !y.AddressAllowed(may, address):
			return changed("the installation closed the address")
		case rev != ch.KeyRev || address != ch.Address:
			return changed("the key or the address is another")
		case a == nil || a.Effect != integration.EffectChange || a.Digest != ch.Digest:
			return changed("the owner agreed to something else")
		case a.Recipient != nil && a.Recipient.Value != ch.Recipient:
			return changed("the owner named someone else to write to")
		case !approved && (a.Mode != integration.ModeAuto || !y.AutoAllowed(ch.Function)),
			!approved && ch.Recipient == "" && !slices.Contains(a.Origins, ch.Origin),
			!approved && ch.Recipient != "" && a.Recipient == nil:
			return changed("a person has to look at it first")
		}
		if err := own(ctx, tx, r); err != nil {
			return err
		}
		if err := stillGoing(ctx, tx, r); err != nil {
			return changed(err.Error())
		}
		tag, err := tx.Exec(ctx, `UPDATE drafts SET called_at = now() WHERE id = $1 AND called_at IS NULL`, d.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errMarked
		}
		behalf := ch.ActsAs
		if behalf == "" {
			if err := tx.QueryRow(ctx, `SELECT 'the key of ' || username FROM accounts WHERE id = $1`, owner).Scan(&behalf); err != nil {
				return err
			}
		}
		mode, by := integration.ModeAuto, ""
		var account *uuid.UUID
		if approved {
			mode, by, account = integration.ModeApproval, d.By, d.ApprovedAccount
		}
		tag, err = tx.Exec(ctx, `
			INSERT INTO tool_changes (draft_id, run_id, agent, access_id, system, function, target, recipient, on_behalf, mode, approved_by, approved_account, fingerprint)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (draft_id) DO UPDATE SET at = now(), outcome = '', finished_at = NULL WHERE tool_changes.outcome = '`+ChangeNotSent+`'`,
			d.ID, r.ID, r.Agent, ch.Access, ch.System, ch.Function, ch.Target, ch.Recipient, behalf, mode, by, account, d.Fingerprint)
		if err == nil && tag.RowsAffected() == 0 {
			err = errMarked
		}
		return err
	})
	if err != nil && !errors.Is(err, errMarked) && !errors.Is(err, errChangedSince) {
		return fmt.Errorf("%w: the change is not marked: %w", driver.ErrNotSent, err)
	}
	return err
}

// systemNow is the system of a change as it is described now: of the organization or the installation, its row locked, or of the package
// of the run, within what the installation lets owners do. nil – there is none.
func (e *Engine) systemNow(ctx context.Context, tx pgx.Tx, r runRow, name string) (*integration.System, integration.Owners, error) {
	snap := &integration.Snapshot{}
	var owners []byte
	if err := tx.QueryRow(ctx, `SELECT coalesce(owners, '{}') FROM integrations_state`).Scan(&owners); err != nil {
		return nil, snap.Owners, err
	}
	if err := json.Unmarshal(owners, &snap.Owners); err != nil {
		return nil, snap.Owners, err
	}
	if y, err := integration.SystemNow(ctx, tx, name, false); err != nil || y != nil {
		return y, snap.Owners, err
	}
	if r.Systems[name] == nil {
		return nil, snap.Owners, nil
	}
	return snap.With(r.Systems).Systems[name], snap.Owners, nil
}

// keep writes what has happened outside, whatever became of the step, and waits for a database that is away.
func (e *Engine) keep(ctx context.Context, write func(ctx context.Context) error) error {
	return outage.Patiently(context.WithoutCancel(ctx), outage.Patience, finalWriteTimeout, write)
}

// uncall says a draft was not called after all: nothing left the core.
func (e *Engine) uncall(ctx context.Context, draft uuid.UUID) error {
	return e.keep(ctx, func(ctx context.Context) error {
		_, err := e.pool.Exec(ctx, `UPDATE drafts SET called_at = NULL WHERE id = $1`, draft)
		return err
	})
}

// unmark takes back the mark of a change that never left.
func (e *Engine) unmark(ctx context.Context, d draftRow) error {
	return e.keep(ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE tool_changes SET outcome = $2, finished_at = now() WHERE draft_id = $1`, d.ID, ChangeNotSent); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE drafts SET called_at = NULL WHERE id = $1`, d.ID)
			return err
		})
	})
}

// unknownChange ends a run whose change may have been made: it is not repeated, people look into the system.
func (e *Engine) unknownChange(ctx context.Context, r runRow, d draftRow, why string) outcome {
	e.settle(ctx, r, d, ChangeUnknown)
	return unknownOutcome(why)
}

// settle keeps what became of a change that left and is not done for sure.
func (e *Engine) settle(ctx context.Context, r runRow, d draftRow, outcome string) {
	if err := e.keep(ctx, func(ctx context.Context) error {
		_, err := e.pool.Exec(ctx, `UPDATE tool_changes SET outcome = $2, finished_at = now() WHERE draft_id = $1 AND outcome = ''`, d.ID, outcome)
		return err
	}); err != nil {
		e.log.Warn("the outcome of a change not kept", "run_id", r.ID, "err", err)
	}
	e.changeEvent(ctx, r, d.Bound, d, outcome)
}

// changeEvent writes to the journal what became of a change: the system, what was changed, in whose name and by
// whose word.
func (e *Engine) changeEvent(ctx context.Context, r runRow, ch integration.Change, d draftRow, outcome string) {
	data := map[string]any{"function": ch.System + "." + ch.Function, "server": ch.System, "outcome": outcome, "approved_by": "auto"}
	if d.ApprovedKind == approvedByPerson {
		data["approved_by"] = d.By
	}
	if ch.Unchecked && outcome == ChangeDone {
		data["unchecked"] = true
	}
	for k, v := range map[string]string{"target": ch.Target, "recipient": ch.Recipient, "on_behalf": ch.ActsAs} {
		if v != "" {
			data[k] = v
		}
	}
	if err := e.ToolEvent(ctx, tools.Event{Kind: tools.EventChangeSent, RunID: r.ID.String(), StageSeq: r.StageSeq, Agent: r.Agent, Scenario: r.Scenario, Data: data}); err != nil {
		e.log.Warn("the event of a change not written", "run_id", r.ID, "err", err)
	}
}

// tellOwner writes that a change waits for the owner where the run answers, else to the shadow channel of the
// connection: a link, because only Charter knows who answers. told is false for a wait of any other action. A
// message that did not go holds nothing up: the wait is in the UI.
func (e *Engine) tellOwner(ctx context.Context, r runRow, draft uuid.UUID) (told bool, err error) {
	var raw []byte
	if err := e.pool.QueryRow(ctx, `SELECT bound FROM drafts WHERE id = $1`, draft).Scan(&raw); err != nil || raw == nil {
		return false, err
	}
	var ch integration.Change
	if err := json.Unmarshal(raw, &ch); err != nil {
		return false, err
	}
	if r.Env.Talk || r.Scn.Transition != nil || len(e.drv.Channels) == 0 {
		return true, nil
	}
	what := ch.FunctionTitle
	for _, v := range []string{ch.Title, ch.Target, ch.RecipientTitle} {
		if v = plain(v); v != "" {
			what += " · " + v
		}
	}
	if r.Scn.listed() {
		if what, err = e.restTitle(ctx, r.Scn, r.ID); err != nil {
			return false, err
		}
	}
	text := fmt.Sprintf("**%s**: %s?", r.Agent, what)
	if link := e.runLink(r.ID); link != "" {
		text += " " + link
	}
	// the owner proved their own direct messages: the question goes there with buttons, and who presses them is known
	if own, err := e.ownerDirect(ctx, r.Agent); err != nil {
		e.log.Warn("the direct messages of the owner not found", "run_id", r.ID, "err", err)
	} else if own != "" {
		if err = e.askOwner(ctx, r, draft, own, text); err == nil {
			return true, nil
		}
		e.log.Warn("the owner is not asked in their direct messages", "run_id", r.ID, "err", err)
	}
	to := r.Env.Reply
	if to == nil {
		if cv, err := ConnectionVersion(ctx, e.pool, r.Agent, r.Connection); err == nil {
			place := cv.Package.Connections[r.Connection].Channels["shadow"]
			if place != "" && cv.Grant != nil && cv.Grant.Surface.ShadowChannel == place {
				to = &driver.Target{Channel: place}
			}
		}
	}
	if to == nil {
		return true, nil
	}
	if _, err := e.post(ctx, driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey, Identities: r.Identities,
		Target: *to, Text: text}); err != nil {
		e.log.Warn("the owner is not told in the channel that a change waits", "run_id", r.ID, "err", err)
	}
	return true, nil
}

// askOwner asks in the direct messages of the owner, as the common bot: only it is in them. The values are those the
// request is made of, put there by the core.
func (e *Engine) askOwner(ctx context.Context, r runRow, draft uuid.UUID, channel, text string) error {
	var wait, fp string
	var action json.RawMessage
	var shown map[string]string
	var deadline time.Time
	if err := e.pool.QueryRow(ctx, `SELECT w.id::text, coalesce(w.fingerprint, d.fingerprint), d.action, w.deadline, d.shown FROM waits w JOIN drafts d ON d.id = w.draft_id
		WHERE d.id = $1 AND w.state = 'open'`, draft).Scan(&wait, &fp, &action, &deadline, &shown); err != nil {
		return err
	}
	if r.Scn.listed() && len(r.Scn.Actions) > 1 {
		action, err := e.restAction(ctx, r.Scn, uuid.MustParse(wait))
		if err != nil {
			return err
		}
		steps, err := e.askedSteps(ctx, r)
		if err != nil {
			return err
		}
		_, err = e.askApproval(ctx, driver.ApprovalRequest{Message: driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey,
			Target: driver.Target{Channel: channel}}, WaitID: wait, DraftID: draft.String(), Fingerprint: fp, Action: action, Deadline: deadline, Steps: steps, Link: e.runLink(r.ID)})
		return err
	}
	var v any
	if err := json.Unmarshal(action, &v); err != nil {
		return err
	}
	values, _ := json.MarshalIndent(v, "", "  ")
	// a value could close the block and draw words of its own over the buttons
	safe := strings.ReplaceAll(string(values), "`", "'")
	names := ""
	for _, arg := range slices.Sorted(maps.Keys(shown)) {
		names += "\n" + plain(arg) + ": " + plain(shown[arg])
	}
	_, err := e.askApproval(ctx, driver.ApprovalRequest{Message: driver.Message{RunID: r.ID.String(), Agent: r.Agent, Connection: r.Connection, ObjectKey: r.ObjectKey,
		Target: driver.Target{Channel: channel}, Text: text + names + "\n```json\n" + safe + "\n```"}, WaitID: wait, DraftID: draft.String(), Fingerprint: fp, Action: action, Deadline: deadline})
	return err
}

// plain is a value a model wrote as one short piece of text: no line of its own and no markup over the buttons.
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("*_`~#>|[]()!@<\\", r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "…"
	}
	return s
}

// ownerDirect is the channel of the direct messages of the bot with the owner of an agent, when they proved it by the
// code for this agent; "" – they did not. It is asked of the chat anew: a login goes from hand to hand, the direct
// messages of two do not.
func (e *Engine) ownerDirect(ctx context.Context, agent string) (string, error) {
	var login string
	var proved []string
	err := e.pool.QueryRow(ctx, `SELECT c.username, array(SELECT p.channel FROM connection_places p
			WHERE p.agent = a.name AND p.org_id = a.org_id AND p.confirmed_at IS NOT NULL AND p.confirmed_by = a.owner_id)
		FROM agents a JOIN accounts c ON c.id = a.owner_id WHERE a.name = $1 AND a.org_id = charter_org()`, agent).Scan(&login, &proved)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(proved) == 0 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	ch, err := e.DirectPlace(ctx, login)
	if err != nil || !slices.Contains(proved, ch) {
		return "", err
	}
	return ch, nil
}

// TellOwner writes to the owner of agents in their direct messages with the bot, by the first of the agents they proved those
// for. Without one nobody is written to: the interface shows the same.
func (e *Engine) TellOwner(ctx context.Context, agents []string, text string) error {
	if len(e.drv.Channels) == 0 {
		return nil
	}
	for _, a := range agents {
		own, err := e.ownerDirect(ctx, a)
		if err != nil {
			return err
		}
		if own == "" {
			continue
		}
		_, err = e.post(ctx, driver.Message{Agent: a, Target: driver.Target{Channel: own}, Text: "**" + strings.Join(agents, ", ") + "**: " + text})
		return err
	}
	return nil
}

// pressedByOwner says whether who pressed a button in the chat is the owner of the agent of a wait: the direct
// messages of the bot with them are those the owner proved. The account is that of the owner.
func (e *Engine) pressedByOwner(ctx context.Context, waitID, login string) (uuid.UUID, bool, error) {
	var agent string
	var owner uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT a.name, a.owner_id FROM waits w JOIN runs r ON r.id = w.run_id JOIN agents a ON a.name = r.agent AND a.org_id = r.org_id
		WHERE w.id = $1`, waitID).Scan(&agent, &owner); err != nil {
		return uuid.Nil, false, err
	}
	own, err := e.ownerDirect(ctx, agent)
	if err != nil || own == "" {
		return uuid.Nil, false, err
	}
	ch, err := e.DirectPlace(ctx, login)
	return owner, err == nil && ch == own, err
}
