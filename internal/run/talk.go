package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/telemetry"
)

// A talk is a conversation of a person with an agent in the UI, about no object (spec 025, S3). It goes
// on the version the connection runs on now, with the rights, the approvals, the pause and the budgets of
// any channel; its answers stay in it. An agent with memory: object is talked to about its objects.

// Why a talk goes in shadow (TalkPlace.Why): the connection is granted in shadow, it has no grant, or
// its web message source does not let the person in and the person is there as the owner of the agent.
const (
	TalkWhyShadow    = "shadow"
	TalkWhyUngranted = "ungranted"
	TalkWhyNoWeb     = "no_web"
)

// Why nothing can be said now (TalkPlace.Closed).
const (
	TalkPaused  = "paused"
	TalkStopped = "stopped"
	TalkNone    = "no_talk" // no scenario starts by a message
	TalkObject  = "object"  // such a scenario works on an object, which has a screen of its own
)

// TalkPlace is where a person talks to an agent and how: active, or shadow – it answers and does nothing.
type TalkPlace struct {
	Connection string `json:"connection,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Why        string `json:"why,omitempty"`
	Closed     string `json:"closed,omitempty"`

	scenario, source string
}

// TalkClosedError refuses a message to an agent nobody can talk to now; Reason is a TalkPlace.Closed.
type TalkClosedError struct{ Reason string }

func (e *TalkClosedError) Error() string {
	return "the agent takes no messages here: " + e.Reason
}

// placeOf picks the connection of an agent a person talks through: live before shadow, then by name. ok is
// false when none lets the person in and the person is not the owner.
func placeOf(conns []batchConn, seenBy, person string, groups []string, owns bool) (best TalkPlace, ok bool) {
	rank, object := 100, false
	for _, c := range conns {
		conn := c.cv.Package.Connections[c.connection]
		for _, m := range messageSources(c.cv.Package, conn) {
			if m.object {
				object = true
				continue
			}
			p := TalkPlace{Connection: c.connection, scenario: m.scenario, source: m.source}
			ct := conn.Triggers[m.source]
			in := ct.Receiver == ReceiverWeb && ct.webAllows(seenBy, person, groups, owns) && c.cv.Mode != EffUngranted
			n := 0
			switch {
			case !in && !owns:
				continue
			case c.cv.Mode == EffPaused:
				p.Closed, n = TalkPaused, 3
			case c.cv.Mode == EffUngranted:
				p.Mode, p.Why, n = ConnShadow, TalkWhyUngranted, 2
			case !in:
				p.Mode, p.Why, n = ConnShadow, TalkWhyNoWeb, 2
			case c.cv.Mode == EffShadow:
				p.Mode, p.Why, n = ConnShadow, TalkWhyShadow, 1
			default:
				p.Mode = ConnActive
			}
			if n < rank {
				best, rank = p, n
			}
		}
	}
	if rank < 100 {
		return best, true
	}
	if !owns {
		return TalkPlace{}, false
	}
	if object {
		return TalkPlace{Closed: TalkObject}, true
	}
	return TalkPlace{Closed: TalkNone}, true
}

type messageSource struct {
	source, scenario string
	object           bool
}

// messageSources are the message sources of the enabled scenarios of a connection, by name; one that
// starts several scenarios answers nobody, as from a channel.
func messageSources(p Package, c Connection) []messageSource {
	by := map[string][]string{}
	for _, s := range c.Scenarios {
		for _, t := range p.Scenarios[s].Triggers {
			if t.Type == "message" {
				by[t.Source] = append(by[t.Source], s)
			}
		}
	}
	var out []messageSource
	for _, src := range sortedNames(by) {
		if len(by[src]) == 1 {
			out = append(out, messageSource{source: src, scenario: by[src][0], object: p.Scenarios[by[src][0]].Memory == "object"})
		}
	}
	return out
}

// TalkAgent is an agent a person may talk to or owns, in the list of the chat.
type TalkAgent struct {
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
	Color string `json:"color,omitempty"`
	// Own: the person owns the agent or administers the organization.
	Own  bool      `json:"own"`
	Talk TalkPlace `json:"talk"`

	seenBy string
}

// TalkAgents are the agents the person sees in the chat, by name: those of the scope, and those of others
// whose web message source lets the person in. A constant number of queries.
func (e *Engine) TalkAgents(ctx context.Context, scope access.Scope, person Person) ([]TalkAgent, error) {
	return e.talkAgents(ctx, scope, person.login(), person.Groups, "")
}

func (e *Engine) talkAgents(ctx context.Context, scope access.Scope, person string, groups []string, only string) ([]TalkAgent, error) {
	var a access.Args
	name, org := a.Arg(only), a.Arg(scope.Org())
	rows, err := e.pool.Query(ctx, `SELECT a.name, a.alias, a.color, a.visible_to, `+access.AgentSeen("a", a.Arg, scope)+` FROM agents a
		WHERE (`+name+` = '' OR a.name = `+name+`) AND (a.org_id = `+org+`::uuid OR a.visible_to = 'installation') ORDER BY a.name`, a...)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TalkAgent, error) {
		var t TalkAgent
		return t, r.Scan(&t.Name, &t.Alias, &t.Color, &t.seenBy, &t.Own)
	})
	out := []TalkAgent{}
	if err != nil || len(all) == 0 {
		return out, err
	}
	names := make([]string, len(all))
	for i := range all {
		names[i] = all[i].Name
	}
	conns, err := connectionVersionsOf(ctx, e.pool, names, e.log.Warn)
	if err != nil {
		return nil, err
	}
	for _, t := range all {
		place, ok := placeOf(conns[t.Name], t.seenBy, person, groups, t.Own)
		if !ok {
			continue
		}
		t.Talk = place
		out = append(out, t)
	}
	return out, e.closeHeld(ctx, out)
}

// closeHeld closes the places of paused and stopped agents, connections and of a held organization.
func (e *Engine) closeHeld(ctx context.Context, agents []TalkAgent) error {
	names := make([]string, len(agents))
	for i := range agents {
		names[i] = agents[i].Name
	}
	rows, err := e.pool.Query(ctx, `SELECT agent, connection, state FROM switches WHERE state <> 'on' AND agent = ANY($1)`, names)
	if err != nil {
		return err
	}
	held := map[[2]string]string{}
	var agent, connection, state string
	if _, err := pgx.ForEachRow(rows, []any{&agent, &connection, &state}, func() error {
		held[[2]string{agent, connection}] = state
		return nil
	}); err != nil {
		return err
	}
	org := ""
	if e.points.Holds() && len(agents) > 0 {
		id, err := workOrg(ctx, e.pool)
		if err != nil {
			return err
		}
		switch e.points.OrgState(ctx, id).State {
		case entitlement.Stopped:
			org = TalkStopped
		case entitlement.ReadOnly:
			org = TalkPaused
		}
	}
	for i := range agents {
		t := &agents[i].Talk
		if t.Closed != "" {
			continue
		}
		t.Closed = org
		for _, s := range []string{held[[2]string{agents[i].Name, ""}], held[[2]string{agents[i].Name, t.Connection}]} {
			switch {
			case strings.HasPrefix(s, "off_"):
				t.Closed = TalkStopped
			case s != "" && t.Closed == "":
				t.Closed = TalkPaused
			}
		}
	}
	return nil
}

// Person is who talks: the actor with the groups that let him in.
type Person struct {
	audit.Actor
	Groups []string
	// Login is the username of the person when a token of theirs acts: it has a name of its own, and what lets people
	// in names people.
	Login string
}

func (p Person) login() string {
	if p.Token != "" && p.Account != uuid.Nil {
		return p.Login
	}
	return p.Name
}

// TalkView is a talk with its place now.
type TalkView struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Connection string     `json:"connection"`
	Title      string     `json:"title"`
	OpenedBy   string     `json:"opened_by"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	Running    bool       `json:"running"`
	// Waits are the open approvals of its runs; LastSeq is where the stream of its events goes on.
	Waits   []WaitView `json:"waits"`
	LastSeq int64      `json:"last_seq"`
	// Own: the caller is the person of the talk; an administrator reads it and writes nothing.
	Own bool `json:"own"`

	account uuid.UUID
}

// titleRunes is how much of the first message names a talk.
const titleRunes = 60

func titleOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) > titleRunes {
		line = strings.TrimSpace(string([]rune(line)[:titleRunes-1])) + "…"
	}
	return line
}

// talkSpace names the ids of talks: a repeated first message opens the talk it opened before.
var talkSpace = uuid.MustParse("6f1c6c1e-7a0b-4f0e-9d5a-2b1f0c9a4d25")

// StartTalk opens a talk with its first message. The talk is made in the transaction that takes the message,
// so none is left empty, and a repeat with the same message id gives the same talk and run.
func (e *Engine) StartTalk(ctx context.Context, scope access.Scope, agent string, who Person, messageID, text string) (talk, runID string, seq int64, dup bool, err error) {
	place, err := e.talkPlace(ctx, scope, agent, "", who)
	if err != nil {
		return "", "", 0, false, err
	}
	id := uuid.NewSHA1(talkSpace, []byte(strings.Join([]string{scope.Org().String(), who.Account.String(), agent, messageID}, "\x00")))
	title := e.mask.In(ctx).String(titleOf(text))
	runID, seq, dup, err = e.talkMessage(ctx, agent, id, place, who, messageID, text, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO conversations (id, agent, connection, account_id, title, title_auto, opened_by)
			VALUES ($1, $2, $3, $4, $5, true, $6) ON CONFLICT (id) DO NOTHING`, id, agent, place.Connection, who.Account, title, who.Name)
		return err
	})
	return id.String(), runID, seq, dup, err
}

// SayTalk takes the next message of a talk. The talk stays with its connection; who may talk and how is
// asked again for each message.
func (e *Engine) SayTalk(ctx context.Context, scope access.Scope, id string, who Person, messageID, text string) (runID string, seq int64, dup bool, err error) {
	t, err := e.talkRow(ctx, e.pool, id)
	if err != nil {
		return "", 0, false, err
	}
	if t.ArchivedAt != nil {
		return "", 0, false, ErrArchived
	}
	place, err := e.talkPlace(ctx, scope, t.Agent, t.Connection, who)
	if err != nil {
		return "", 0, false, err
	}
	return e.talkMessage(ctx, t.Agent, uuid.MustParse(t.ID), place, who, messageID, text, nil)
}

// talkPlace is the place of a person with one agent; connection narrows it to that connection.
func (e *Engine) talkPlace(ctx context.Context, scope access.Scope, agent, connection string, who Person) (TalkPlace, error) {
	var a access.Args
	name, org := a.Arg(agent), a.Arg(scope.Org())
	var own bool
	var seenBy string
	err := e.pool.QueryRow(ctx, `SELECT a.visible_to, `+access.AgentSeen("a", a.Arg, scope)+` FROM agents a
		WHERE a.name = `+name+` AND (a.org_id = `+org+`::uuid OR a.visible_to = 'installation')`, a...).Scan(&seenBy, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return TalkPlace{}, ErrAgentNotFound
	}
	if err != nil {
		return TalkPlace{}, err
	}
	conns, err := connectionVersionsOf(ctx, e.pool, []string{agent}, e.log.Warn)
	if err != nil {
		return TalkPlace{}, err
	}
	of := conns[agent]
	if connection != "" {
		of = slices.DeleteFunc(of, func(c batchConn) bool { return c.connection != connection })
	}
	place, ok := placeOf(of, seenBy, who.login(), who.Groups, own)
	if !ok {
		return TalkPlace{}, ErrAgentNotFound
	}
	one := []TalkAgent{{Name: agent, Talk: place}}
	if err := e.closeHeld(ctx, one); err != nil {
		return TalkPlace{}, err
	}
	if c := one[0].Talk.Closed; c != "" {
		return TalkPlace{}, &TalkClosedError{Reason: c}
	}
	return place, nil
}

func (e *Engine) talkMessage(ctx context.Context, agent string, id uuid.UUID, place TalkPlace, who Person, messageID, text string,
	open func(context.Context, pgx.Tx) error) (runID string, seq int64, dup bool, err error) {
	conv := id.String()
	payload, err := json.Marshal(map[string]string{"conversation": conv, "message_id": messageID, "author": who.Name, "text": text})
	if err != nil {
		return "", 0, false, err
	}
	runID, dup, err = e.Accept(ctx, agent, place.scenario, Envelope{
		DeliveryID: conv + ":" + messageID,
		Trigger:    Trigger{Type: "message", Source: place.source},
		Connection: place.Connection,
		Object:     Object{Key: conv},
		Initiator:  Initiator{Kind: "human", ID: who.Name, Account: who.Account.String()},
		// what the place says holds although the connection is live: the owner is not let in by it
		Shadow:       place.Mode == ConnShadow,
		Conversation: &Conversation{ID: conv, MessageID: messageID, Author: who.Name, Text: text},
		Talk:         true,
		Payload:      payload,
		Trace:        telemetry.New(""),
		open:         open,
	})
	if err != nil {
		return "", 0, false, err
	}
	err = e.pool.QueryRow(ctx, `SELECT seq FROM conversation_messages WHERE run_id = $1 AND role = 'user'`, runID).Scan(&seq)
	return runID, seq, dup, err
}

func talkID(env Envelope) *uuid.UUID {
	if s, ok := streamOf(env); ok && s.talk {
		return &s.id
	}
	return nil
}

// uiConversation says whether id is a conversation of the UI: a talk or one about an object.
func (e *Engine) uiConversation(ctx context.Context, id string) (bool, error) {
	cid, err := uuid.Parse(id)
	if err != nil {
		return false, nil
	}
	var ok bool
	err = e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM conversations WHERE id = $1)`, cid).Scan(&ok)
	return ok, err
}

const talkColumns = `c.id::text, c.agent, c.connection, c.title, c.opened_by, c.created_at, c.updated_at, c.archived_at, c.last_seq, c.account_id,
	EXISTS (SELECT 1 FROM runs r WHERE r.conversation_id = c.id AND r.state <> 'done')`

func scanTalk(row pgx.Row) (TalkView, error) {
	t := TalkView{Waits: []WaitView{}}
	err := row.Scan(&t.ID, &t.Agent, &t.Connection, &t.Title, &t.OpenedBy, &t.CreatedAt, &t.UpdatedAt, &t.ArchivedAt, &t.LastSeq, &t.account, &t.Running)
	return t, err
}

func (e *Engine) talkRow(ctx context.Context, q Querier, id string) (TalkView, error) {
	cid, err := uuid.Parse(id)
	if err != nil {
		return TalkView{}, ErrConversationNotFound
	}
	t, err := scanTalk(q.QueryRow(ctx, `SELECT `+talkColumns+` FROM conversations c WHERE c.id = $1 AND c.object_id IS NULL`, cid))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrConversationNotFound
	}
	return t, err
}

// Talk is the snapshot of a talk for account without its messages.
func (e *Engine) Talk(ctx context.Context, account uuid.UUID, id string) (TalkView, error) {
	tx, err := e.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return TalkView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t, err := e.talkRow(ctx, tx, id)
	if err != nil {
		return t, err
	}
	t.Own = t.account == account
	t.Waits, err = collect(ctx, tx, `SELECT `+waitColumns+` FROM `+waitTables+` WHERE r.conversation_id = $1 AND w.state = 'open' ORDER BY w.created_at`,
		func(rows pgx.Rows) (WaitView, error) { return scanWait(rows) }, t.ID)
	for i := range t.Waits {
		if err == nil {
			err = t.Waits[i].withSteps(ctx, tx)
		}
	}
	return t, err
}

const (
	waitColumns = `w.id::text, w.run_id::text, d.action, coalesce(w.fingerprint, d.fingerprint), w.deadline, d.initiator, d.summary, d.bound,
	coalesce(v.package -> 'scenarios' -> r.scenario ->> 'action', ''),
	coalesce(v.package -> 'scenarios' -> r.scenario -> 'approval' -> 'approvers', '[]'),
	coalesce((v.package -> 'scenarios' -> r.scenario -> 'approval' ->> 'distinct_approver')::bool,
		(v.package -> 'scenarios' -> r.scenario -> 'question' ->> 'distinct_approver')::bool, false),
	CASE WHEN w.fingerprint IS NOT NULL THEN v.package -> 'scenarios' -> r.scenario END`
	waitTables = `waits w JOIN runs r ON r.id = w.run_id JOIN drafts d ON d.id = w.draft_id JOIN agent_versions v ON v.id = r.agent_version_id`
)

func scanWait(row pgx.CollectableRow) (WaitView, error) {
	var w WaitView
	err := row.Scan(&w.ID, &w.RunID, &w.Action, &w.Fingerprint, &w.Deadline, &w.Initiator, &w.Summary, &w.Change, &w.Tool, &w.Approvers, &w.Distinct, &w.scenario)
	return w, err
}

// withSteps adds to a question about several changes the plan it is of; any other stays as it is.
func (w *WaitView) withSteps(ctx context.Context, q Querier) error {
	if w.scenario == nil {
		return nil
	}
	var scn Scenario
	if err := json.Unmarshal(w.scenario, &scn); err != nil {
		return err
	}
	id, err := uuid.Parse(w.RunID)
	if err != nil {
		return err
	}
	rows, err := readPlan(ctx, q, id, scn, false)
	if err != nil {
		return err
	}
	w.Tool, w.Action, w.Steps = "", json.RawMessage(`null`), stepViews(scn, rows, planOf(rows))
	return nil
}

// OpenWait is an open wait with the parameters people confirm: for whoever may answer it.
func (e *Engine) OpenWait(ctx context.Context, id string) (WaitView, error) {
	rows, err := e.pool.Query(ctx, `SELECT `+waitColumns+` FROM `+waitTables+` WHERE w.id = $1 AND w.state = 'open'`, id)
	if err != nil {
		return WaitView{}, err
	}
	w, err := pgx.CollectExactlyOneRow(rows, scanWait)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrWaitClosed
	}
	if err == nil {
		err = w.withSteps(ctx, e.pool)
	}
	return w, err
}

// MayAnswer says whether account has a role that answers the wait: on its object, or as the person of its talk.
func (e *Engine) MayAnswer(ctx context.Context, id string, account uuid.UUID) (bool, error) {
	var ok bool
	err := e.pool.QueryRow(ctx, `SELECT `+mayAnswer("$2", approverRole("$2"))+` FROM `+waitTables+` WHERE w.id = $1`, id, nullAccount(account)).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrWaitNotFound
	}
	return ok, err
}

// TalkVisible says whether the scope may read a talk and whether it is its own (access.TalkVisible).
func (e *Engine) TalkVisible(ctx context.Context, scope access.Scope, id string) (own bool, err error) {
	return access.TalkVisible(ctx, e.pool, scope, id)
}

// TalkRead writes to the audit log that someone reads what is of the talk of another person: target is the
// talk or a wait in it, what is what is read of it.
func (e *Engine) TalkRead(ctx context.Context, by audit.Actor, target, what string) error {
	return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return writeAudit(ctx, tx, by, audit.ConversationRead, target, map[string]string{"what": what})
	})
}

// TalkMessages is a page of the messages of a talk, oldest first.
func (e *Engine) TalkMessages(ctx context.Context, id string, p MessagePage) ([]MessageView, error) {
	t, err := e.talkRow(ctx, e.pool, id)
	if err != nil {
		return nil, err
	}
	return e.messagePage(ctx, t.Agent, t.Connection, t.ID, p)
}

// UpdateTalk renames or archives a talk.
func (e *Engine) UpdateTalk(ctx context.Context, account uuid.UUID, id string, title *string, archived *bool) (TalkView, error) {
	if title != nil {
		masked := e.mask.In(ctx).String(*title)
		title = &masked
	}
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE conversations SET title = coalesce($2, title), title_auto = title_auto AND $2::text IS NULL,
			archived_at = CASE WHEN $3::bool IS NULL THEN archived_at WHEN $3 THEN coalesce(archived_at, now()) END
			WHERE id = $1 AND object_id IS NULL`, id, title, archived)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConversationNotFound
		}
		t, err := e.talkRow(ctx, tx, id)
		if err != nil {
			return err
		}
		_, err = stream{id: uuid.MustParse(t.ID), talk: true}.append(ctx, tx, "conversation",
			ConversationView{ID: t.ID, Title: t.Title, OpenedBy: t.OpenedBy, CreatedAt: t.CreatedAt, ArchivedAt: t.ArchivedAt})
		return err
	})
	if err != nil {
		return TalkView{}, err
	}
	return e.Talk(ctx, account, id)
}

// StopTalk stops the runs that answer in a talk, those waiting for a person too; n is how many. One that acts
// already is not cut: with nothing else to stop it is ErrRunActing.
func (e *Engine) StopTalk(ctx context.Context, id string, who audit.Actor) (n int, err error) {
	rows, err := e.pool.Query(ctx, `SELECT id FROM runs WHERE conversation_id = $1 AND state <> 'done' ORDER BY received_at DESC`, id)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}
	acting := false
	for _, run := range ids {
		_, err := e.CancelAs(ctx, run, who, "stopped in the conversation")
		switch {
		case errors.Is(err, ErrRunFinished):
		case errors.Is(err, ErrRunActing):
			acting = true
		case err != nil:
			return n, fmt.Errorf("stop run %s: %w", run, err)
		default:
			n++
		}
	}
	if n == 0 && acting {
		return 0, ErrRunActing
	}
	return n, nil
}

// RateTalk is RateMessage in a talk.
func (e *Engine) RateTalk(ctx context.Context, id string, seq int64, person, value string) (string, *string, error) {
	t, err := e.talkRow(ctx, e.pool, id)
	if err != nil {
		return "", nil, err
	}
	return e.rate(ctx, t.Agent, t.Connection, t.ID, seq, person, value)
}

// TalkEvents is Events of a talk.
func (e *Engine) TalkEvents(ctx context.Context, id string, after int64, limit int) ([]Event, int64, error) {
	cid, err := uuid.Parse(id)
	if err != nil {
		return nil, 0, ErrConversationNotFound
	}
	return e.events(ctx, stream{id: cid, talk: true}, after, limit)
}

// talksListed is how many talks the list of the chat gives, the last spoken in first.
const talksListed = 200

// Talks are the open talks of an account, the last spoken in first, at most talksListed.
func (e *Engine) Talks(ctx context.Context, scope access.Scope) ([]ChatConversation, error) {
	rows, err := e.pool.Query(ctx, `SELECT c.id::text, c.agent, c.title, c.updated_at,
		EXISTS (SELECT 1 FROM runs r WHERE r.conversation_id = c.id AND r.state <> 'done'),
		EXISTS (SELECT 1 FROM runs r JOIN waits w ON w.run_id = r.id AND w.state = 'open' WHERE r.conversation_id = c.id AND r.state <> 'done')
		FROM conversations c WHERE c.account_id = $1 AND c.org_id = $2::uuid AND c.object_id IS NULL AND c.archived_at IS NULL
		ORDER BY c.updated_at DESC, c.id LIMIT $3`, scope.Account(), scope.Org(), talksListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChatConversation, error) {
		var c ChatConversation
		return c, r.Scan(&c.ID, &c.Agent, &c.Title, &c.UpdatedAt, &c.Running, &c.Waiting)
	})
}

// TalkRetention is how long a talk nobody speaks in keeps what was said. Its row stays: the runs of it stay
// closed to the owner of the agent.
const TalkRetention = 180 * 24 * time.Hour

func (e *Engine) cleanupTalks(ctx context.Context, before time.Time) (int64, error) {
	if _, err := e.pool.Exec(ctx, `UPDATE conversations SET archived_at = now(), title = '' WHERE object_id IS NULL AND updated_at < $1
		AND (archived_at IS NULL OR title <> '')`, before); err != nil {
		return 0, err
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM conversation_events e USING conversations c
		WHERE c.id = e.conversation_id AND c.object_id IS NULL AND c.updated_at < $1`, before); err != nil {
		return 0, err
	}
	tag, err := e.pool.Exec(ctx, `DELETE FROM conversation_messages m USING conversations c
		WHERE m.agent = c.agent AND m.connection = c.connection AND m.conversation = c.id::text AND c.object_id IS NULL AND c.updated_at < $1`, before)
	return tag.RowsAffected(), err
}
