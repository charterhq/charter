// Package audit writes the audit log (spec 022): who did what in which organization. A row is
// written only in the transaction of the change it tells of, so a change rolled back leaves none, and
// the base refuses to change or remove it after. No personal data goes in: an account is its id, its
// name is read from accounts when the log is read.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Kind is who acts.
type Kind string

// Kinds of actors.
const (
	KindPerson Kind = "person"
	// KindAgent is an agent acting for a person (OnBehalf): it published or acted after that
	// person confirmed it.
	KindAgent Kind = "agent"
	// KindToken is a bearer token of the core; Account is its owner, if it has one.
	KindToken Kind = "token"
	// KindOperator is the operator of the installation on its routes; an administrator of an
	// organization sees it as such, without a name.
	KindOperator Kind = "operator"
	// KindSystem is the core itself: a stop of a stopped organization, a generator of a stand.
	KindSystem Kind = "system"
)

// Source is the kind of channel an action came by, not an address.
type Source string

// Sources.
const (
	SourceUI       Source = "ui"
	SourceAPI      Source = "api"
	SourceCLI      Source = "cli"
	SourceChat     Source = "chat"
	SourceSchedule Source = "schedule"
	SourceSystem   Source = "system"
)

// Action is what was done; every action is a constant of Actions.
type Action string

// Actions of the log (FR-030). A test makes each of them write a row it checks.
const (
	AuthLogin  Action = "auth.login"
	AuthLogout Action = "auth.logout"
	// RequestDenied is a 403 on a route that changes or reads what an organization administers.
	RequestDenied Action = "request.denied"

	AccountPlatform     Action = "account.platform"
	OrganizationCreate  Action = "organization.create"
	OrganizationState   Action = "organization.state"
	OrganizationMember  Action = "organization.member"
	EntitlementOverride Action = "entitlement.override"

	TokenOwner  Action = "token.owner"
	TokenAgents Action = "token.agents"

	SecretSet    Action = "secret.set"
	SecretDelete Action = "secret.delete"
	SecretRekey  Action = "secret.rekey"

	AccessSet       Action = "access.set"
	AccessChecked   Action = "access.checked"
	AccessConsented Action = "access.consented"
	AccessRevoked   Action = "access.revoked"

	// LinkKeySet is the key a person chose to read links with; LinkRead is a text read by one for an agent, without its
	// address: names of people are in addresses.
	LinkKeySet Action = "link_key.set"
	LinkRead   Action = "link.read"

	// KeySet and the others are a key a person has for a system, whichever agents work with it.
	KeySet      Action = "key.set"
	KeyReplaced Action = "key.replaced"
	KeyRenamed  Action = "key.renamed"
	KeyChecked  Action = "key.checked"
	KeyDeleted  Action = "key.deleted"
	KeyRevoked  Action = "key.revoked"
	// KeyRejected is a key a person typed that is not kept: the system does not take it, or it does and is of another
	// account, or its name is taken.
	KeyRejected Action = "key.rejected"
	// SignInClient is Charter introduced to a server where people sign in to a system.
	SignInClient Action = "sign_in.client"
	// SignInRevoked is a service asked to forget what a person allowed there, and what it said.
	SignInRevoked Action = "sign_in.revoked"

	// SystemStop and SystemResume are a system people stopped for the installation or an organization.
	SystemStop Action = "system.stopped"
	// SystemSwitched is what a person switched on and off for all their agents, SystemClosed what an administrator
	// closed for the organization and opened again.
	SystemSwitched Action = "system.switched"
	SystemClosed   Action = "system.closed"
	SystemResume   Action = "system.resumed"
	// SystemAdded and the others are a system an administrator added for the organization.
	SystemAdded   Action = "system.added"
	SystemEdited  Action = "system.edited"
	SystemRemoved Action = "system.removed"

	// PackagePublish is a version published by the API or by an agent's @publish; PackageApply by
	// agentd apply.
	PackagePublish    Action = "package.publish"
	PackageApply      Action = "package.apply"
	IntegrationsApply Action = "integrations.apply"
	SkillsForget      Action = "skills.forget"

	AgentSettings    Action = "agent.settings"
	AgentVisibleTo   Action = "agent.visible_to"
	AgentTransfer    Action = "agent.transfer"
	Switch           Action = "switch"
	ConnectionLive   Action = "connection.live"
	ConnectionRevoke Action = "connection.revoke"

	// ChannelConfirm is a channel an agent may write to, proved by a code.
	ChannelConfirm Action = "channel.confirm"
	// MessengerLinked is the person of the chat an account proved to be.
	MessengerLinked Action = "messenger.linked"
	// OrganizationSettings is what an administrator set for the organization (who turns agents live).
	OrganizationSettings Action = "organization.settings"

	WebhookKeySet    Action = "webhook.key.set"
	WebhookKeyRevoke Action = "webhook.key.revoke"
	// WebhookBody is a body of an event a person opened.
	WebhookBody   Action = "webhook.body"
	WebhookReplay Action = "webhook.replay"
	WebhookClear  Action = "webhook.clear"

	ObjectCreate     Action = "object.create"
	ObjectUpdate     Action = "object.update"
	ObjectMembers    Action = "object.members"
	ObjectTransition Action = "object.transition"
	ObjectStage      Action = "object.stage"
	ObjectRun        Action = "object.run"
	// ObjectPrepare and ObjectPrepareStop: the preparation of a transition began or was stopped by a person.
	ObjectPrepare     Action = "object.prepare"
	ObjectPrepareStop Action = "object.prepare_stop"
	// ObjectAnswer: a person answered questions of a preparation; which ones, never what was said.
	ObjectAnswer Action = "object.answer"
	RunCancel    Action = "run.cancel"
	// WaitAnswer is an answer to a question about the changes of a run: what was agreed to and what was left out.
	WaitAnswer Action = "wait.answer"
	// DraftOpen and DraftRebase are of the draft of a published agent: opened, moved to a newer version.
	DraftOpen   Action = "draft.open"
	DraftRebase Action = "draft.rebase"

	// ConversationRead is an administrator reading the talk of another person with an agent.
	ConversationRead Action = "conversation.read"
	JournalBody      Action = "journal.body"
	JournalContext   Action = "journal.context"
	ScriptsEval      Action = "scripts.eval"
	EvalRun          Action = "eval.run"
)

// Actions is every action of the log.
var Actions = []Action{
	AuthLogin, AuthLogout, RequestDenied,
	AccountPlatform, OrganizationCreate, OrganizationState, OrganizationMember, EntitlementOverride,
	TokenOwner, TokenAgents,
	SecretSet, SecretDelete, SecretRekey,
	AccessSet, AccessChecked, AccessConsented, AccessRevoked, SystemStop, SystemResume,
	KeySet, KeyReplaced, KeyRenamed, KeyChecked, KeyDeleted, KeyRevoked, KeyRejected, SignInClient, SignInRevoked, SystemSwitched, SystemClosed, SystemAdded, SystemEdited, SystemRemoved,
	LinkKeySet, LinkRead,
	PackagePublish, PackageApply, IntegrationsApply, SkillsForget,
	AgentSettings, AgentVisibleTo, AgentTransfer, Switch, ConnectionLive, ConnectionRevoke,
	ChannelConfirm, MessengerLinked, OrganizationSettings,
	WebhookKeySet, WebhookKeyRevoke, WebhookBody, WebhookReplay, WebhookClear,
	ObjectCreate, ObjectUpdate, ObjectMembers, ObjectTransition, ObjectStage, ObjectRun, ObjectPrepare, ObjectPrepareStop, ObjectAnswer, RunCancel, WaitAnswer,
	DraftOpen, DraftRebase,
	ConversationRead, JournalBody, JournalContext, ScriptsEval, EvalRun,
}

// Actor is who acts. Name is how journals of runs and objects show it, as it was then; the audit log
// never keeps it, except the name of a token or of the core itself.
type Actor struct {
	Name    string
	Account uuid.UUID
	// Kind: empty is a token when Token is set, a person with an account, else the core.
	Kind  Kind
	Token string
	// OnBehalf is the person an agent acts for.
	OnBehalf uuid.UUID
	Agent    string
	Run      uuid.UUID
	// Source: empty is the core for KindSystem, else the API.
	Source Source
}

// System is the core acting by itself under name.
func System(name string) Actor { return Actor{Name: name, Kind: KindSystem, Source: SourceSystem} }

// Entry is a row of the log.
type Entry struct {
	// Org is the organization of the row: uuid.Nil is the one of the context (none over every
	// organization: an event of the installation). Installation makes it an event of the installation
	// whatever the context.
	Org          uuid.UUID
	Installation bool

	ActorKind Kind
	Account   uuid.UUID
	Token     string
	OnBehalf  uuid.UUID
	Agent     string
	Run       uuid.UUID
	Action    Action
	Target    string
	// Outcome: empty is ok.
	Outcome string
	Source  Source
	// Details are ids and values of settings: no names, no addresses, no secrets.
	Details any
}

// Entry is the row of action on target by a.
func (a Actor) Entry(action Action, target string, details any) Entry {
	kind := a.Kind
	switch {
	case kind != "":
	case a.Token != "":
		kind = KindToken
	case a.Account != uuid.Nil:
		kind = KindPerson
	default:
		kind = KindSystem
	}
	src := a.Source
	if src == "" {
		src = SourceAPI
		if kind == KindSystem {
			src = SourceSystem
		}
	}
	token := a.Token
	if token == "" && kind == KindSystem {
		token = a.Name // the core under a name of its own: no person
	}
	return Entry{ActorKind: kind, Account: a.Account, Token: token, OnBehalf: a.OnBehalf, Agent: a.Agent, Run: a.Run,
		Action: action, Target: target, Source: src, Details: details}
}

// In is e in organization org, whatever the context: the operator acts over every organization.
func (e Entry) In(org uuid.UUID) Entry { e.Org = org; return e }

// OfInstallation is e as an event of the installation, of no organization.
func (e Entry) OfInstallation() Entry { e.Installation = true; return e }

// Write adds e to the log in tx: the change and its row commit or roll back together.
func Write(ctx context.Context, tx pgx.Tx, e Entry) error {
	if !slices.Contains(Actions, e.Action) {
		return fmt.Errorf("audit: %q is no action of the log", e.Action)
	}
	if e.ActorKind == "" || e.Source == "" {
		return fmt.Errorf("audit: %s without who or where from", e.Action)
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	outcome := e.Outcome
	if outcome == "" {
		outcome = "ok"
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_log (org_id, actor_kind, actor_account, actor_token, on_behalf_account, agent, run_id,
		                       action, target, outcome, source, details)
		VALUES (CASE WHEN $1 THEN NULL ELSE coalesce($2, charter_org()) END, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		e.Installation, nilID(e.Org), string(e.ActorKind), nilID(e.Account), e.Token, nilID(e.OnBehalf), e.Agent, nilID(e.Run),
		string(e.Action), e.Target, outcome, string(e.Source), b)
	return err
}

func nilID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// Row is a row of the log as it is read: the names of the accounts are read with it, from the
// accounts of now.
type Row struct {
	ID           int64           `json:"id"`
	At           time.Time       `json:"at"`
	Org          *uuid.UUID      `json:"org_id"`
	ActorKind    Kind            `json:"actor_kind"`
	ActorAccount *uuid.UUID      `json:"actor_account"`
	ActorName    string          `json:"actor_name"`
	ActorToken   string          `json:"actor_token"`
	OnBehalf     *uuid.UUID      `json:"on_behalf_account"`
	OnBehalfName string          `json:"on_behalf_name"`
	Agent        string          `json:"agent"`
	Run          *uuid.UUID      `json:"run_id"`
	Action       string          `json:"action"`
	Target       string          `json:"target"`
	Outcome      string          `json:"outcome"`
	Source       string          `json:"source"`
	Details      json.RawMessage `json:"details"`
	// Cursor is where an export goes on after this row: "xid:id".
	Cursor string `json:"cursor,omitempty"`
}

// Filter narrows a read of the log. Org is the organization read; uuid.Nil reads the log of the
// installation (its events and what the operator did), over every organization.
type Filter struct {
	Org      uuid.UUID
	From, To time.Time
	// Actor is an account id or the name of a token, as actor or as the one an agent acted for.
	Actor string
	// Action is an action, or a prefix of actions ending with a dot ("organization.").
	Action  string
	Target  string
	Outcome string
}

// where is the condition of f over the columns of audit_log l, with its arguments from $1.
func (f Filter) where() (string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	if f.Org == uuid.Nil {
		conds = append(conds, `(l.org_id IS NULL OR l.actor_kind = 'operator')`)
	} else {
		conds = append(conds, `l.org_id = `+arg(f.Org))
	}
	if !f.From.IsZero() {
		conds = append(conds, `l.at >= `+arg(f.From))
	}
	if !f.To.IsZero() {
		conds = append(conds, `l.at < `+arg(f.To))
	}
	if f.Actor != "" {
		a := arg(f.Actor)
		conds = append(conds, `(l.actor_account::text = `+a+` OR l.on_behalf_account::text = `+a+` OR l.actor_token = `+a+`)`)
	}
	switch {
	case strings.HasSuffix(f.Action, "."):
		conds = append(conds, `starts_with(l.action, `+arg(f.Action)+`)`)
	case f.Action != "":
		conds = append(conds, `l.action = `+arg(f.Action))
	}
	if f.Target != "" {
		conds = append(conds, `l.target = `+arg(f.Target))
	}
	if f.Outcome != "" {
		conds = append(conds, `l.outcome = `+arg(f.Outcome))
	}
	return strings.Join(conds, " AND "), args
}

const rowColumns = `l.id, l.at, l.org_id, l.actor_kind, l.actor_account, l.actor_token, l.on_behalf_account, l.agent, l.run_id,
	l.action, l.target, l.outcome, l.source, l.details, l.xid::text`

// Querier is a pool, a connection or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Feed reads the newest rows of the log past cursor (empty: from the newest), at most limit; next is
// the cursor of the next page, empty after the last. The operator is named in the log of an
// organization only as the operator of the installation.
func Feed(ctx context.Context, q Querier, f Filter, cursor string, limit int) (rows []Row, next string, err error) {
	where, args := f.where()
	if cursor != "" {
		at, id, ok := strings.Cut(cursor, ",")
		t, terr := time.Parse(time.RFC3339Nano, at)
		n, nerr := strconv.ParseInt(id, 10, 64)
		if !ok || terr != nil || nerr != nil {
			return nil, "", ErrCursor
		}
		args = append(args, t, n)
		where += fmt.Sprintf(` AND (l.at, l.id) < ($%d, $%d)`, len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err = read(ctx, q, f.Org, `SELECT `+rowColumns+` FROM audit_log l WHERE `+where+
		fmt.Sprintf(` ORDER BY l.at DESC, l.id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	for i := range rows {
		rows[i].Cursor = "" // a cursor of the export, not of the feed
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = last.At.Format(time.RFC3339Nano) + "," + strconv.FormatInt(last.ID, 10)
	}
	return rows, next, nil
}

// Export reads, after cursor "xid:id" (empty: from the start), at most limit rows in the order they
// committed in: only transactions older than every running one, so a row that commits later never
// lands before a cursor already handed out.
func Export(ctx context.Context, q Querier, f Filter, after string, limit int) ([]Row, error) {
	where, args := f.where()
	if after != "" {
		x, id, ok := strings.Cut(after, ":")
		n, nerr := strconv.ParseInt(id, 10, 64)
		if _, xerr := strconv.ParseUint(x, 10, 64); !ok || nerr != nil || xerr != nil {
			return nil, ErrCursor
		}
		args = append(args, x, n)
		where += fmt.Sprintf(` AND (l.xid, l.id) > ($%d::xid8, $%d)`, len(args)-1, len(args))
	}
	args = append(args, limit)
	return read(ctx, q, f.Org, `SELECT `+rowColumns+` FROM audit_log l WHERE `+where+
		` AND l.xid < pg_snapshot_xmin(pg_current_snapshot())`+
		fmt.Sprintf(` ORDER BY l.xid, l.id LIMIT $%d`, len(args)), args...)
}

// ErrCursor means a cursor that no read of the log handed out.
var ErrCursor = errors.New("audit: bad cursor")

func read(ctx context.Context, q Querier, org uuid.UUID, sql string, args ...any) ([]Row, error) {
	rs, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rs, func(r pgx.CollectableRow) (Row, error) {
		var x Row
		var xid string
		err := r.Scan(&x.ID, &x.At, &x.Org, &x.ActorKind, &x.ActorAccount, &x.ActorToken, &x.OnBehalf, &x.Agent, &x.Run,
			&x.Action, &x.Target, &x.Outcome, &x.Source, &x.Details, &xid)
		x.Cursor = xid + ":" + strconv.FormatInt(x.ID, 10)
		return x, err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	// the names, over every organization: a member who left keeps the name in the log
	var ids []uuid.UUID
	for _, x := range out {
		for _, id := range []*uuid.UUID{x.ActorAccount, x.OnBehalf} {
			if id != nil && !slices.Contains(ids, *id) {
				ids = append(ids, *id)
			}
		}
	}
	names := map[uuid.UUID]string{}
	if len(ids) > 0 {
		var o *uuid.UUID
		if org != uuid.Nil {
			o = &org
		}
		rs, err := q.Query(ctx, `SELECT account, name FROM charter_audit_names($1, $2)`, o, ids)
		if err != nil {
			return nil, err
		}
		var id uuid.UUID
		var name string
		if _, err := pgx.ForEachRow(rs, []any{&id, &name}, func() error { names[id] = name; return nil }); err != nil {
			return nil, err
		}
	}
	for i := range out {
		x := &out[i]
		if x.ActorAccount != nil && !(x.ActorKind == KindOperator && org != uuid.Nil) {
			x.ActorName = names[*x.ActorAccount]
		}
		if x.ActorKind == KindOperator && org != uuid.Nil {
			x.ActorAccount, x.ActorToken = nil, "" // the operator of the installation, as an organization sees it
		}
		if x.OnBehalf != nil {
			x.OnBehalfName = names[*x.OnBehalf]
		}
	}
	return out, nil
}
