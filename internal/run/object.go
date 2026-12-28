package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/charterhq/charter/internal/files"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

// Errors of object calls; the API maps them to codes.
var (
	ErrObjectNotFound       = errors.New("object not found")
	ErrConversationNotFound = errors.New("conversation not found")
	ErrNoObjectSpec         = errors.New("agent has no spec.object")
	ErrNoWebSource          = errors.New("connection binds no message source with receiver web")
	ErrArchived             = errors.New("object is archived")
	// ErrFrozen means the object left its first stage: its state went out with the transition and
	// changes where it went (for the builder – in the MR with the brief), not here.
	ErrFrozen = errors.New("the state is frozen after the first stage")
)

// FieldConflictError means people changed a field after the version the edit was based on.
type FieldConflictError struct {
	Field   string `json:"field"`
	Rev     int64  `json:"rev"`
	Current any    `json:"current"`
}

func (e *FieldConflictError) Error() string {
	return fmt.Sprintf("field %s changed since the edit started (now at rev %d)", e.Field, e.Rev)
}

// InvalidError is an edit the object schema refuses.
type InvalidError struct{ Problems []string }

func (e *InvalidError) Error() string { return "invalid: " + strings.Join(e.Problems, "; ") }

// NotifyChannel is the PostgreSQL channel that wakes event streams: the payload is "<id of the object or
// the talk>:<seq>".
const NotifyChannel = "charter_objects"

// FieldSource says where the current value of a state path came from.
type FieldSource struct {
	Rev            int64     `json:"rev"`
	Source         string    `json:"source"` // conversation, person
	ConversationID string    `json:"conversation_id,omitempty"`
	RunID          string    `json:"run_id,omitempty"`
	By             string    `json:"by"`
	At             time.Time `json:"at"`
}

// Member is a role of a person on an object.
type Member struct {
	Person string `json:"person"`
	Role   string `json:"role"` // owner, member
	// Account is the account of the role (an id); a role without one, from before accounts, gives no
	// rights until the person logs in. In a change of roles a person is named by account or by a
	// username that only one account has.
	Account string `json:"account,omitempty"`
}

// MemberError is a person a change of roles cannot name: unknown_person (no account has the
// username) or ambiguous_person (more than one has: name the account).
type MemberError struct {
	Code, Person string
}

func (e *MemberError) Error() string {
	if e.Code == "ambiguous_person" {
		return fmt.Sprintf("%q is the username of more than one account: name the account", e.Person)
	}
	return fmt.Sprintf("no account is named %q: the person logs in first", e.Person)
}

// ConversationView is a conversation about an object, without its messages.
type ConversationView struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	OpenedBy   string     `json:"opened_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

// MessageView is a message of a conversation.
type MessageView struct {
	Seq          int64     `json:"seq"`
	MessageID    string    `json:"message_id,omitempty"`
	Conversation string    `json:"conversation"`
	Role         string    `json:"role"` // user, agent
	Author       string    `json:"author"`
	Text         string    `json:"text"`
	RunID        string    `json:"run_id,omitempty"`
	Fields       []string  `json:"fields"`
	At           time.Time `json:"at"`
	// An agent's answer: running while the run works on it, then done, stopped or failed; its parts when the
	// core wrote it in parts (answers from before that have text and fields only).
	Status string `json:"status,omitempty"`
	Parts  []Part `json:"parts,omitempty"`
	// Rating is the reader's own rating of an agent's answer: up, down or empty.
	Rating string `json:"rating,omitempty"`
}

// ArtifactView is something an agent created for the object in an external system.
type ArtifactView struct {
	System    string    `json:"system"`
	Ref       string    `json:"ref"`
	RunID     string    `json:"run_id"`
	CreatedAt time.Time `json:"created_at"`
	// What it is for its stage and where to open it, when a transition made it.
	Kind  string `json:"kind,omitempty"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url,omitempty"`
	Stage string `json:"stage,omitempty"`
}

// WaitView is an open approval of a run about the object.
type WaitView struct {
	ID          string          `json:"id"`
	RunID       string          `json:"run_id"`
	Action      json.RawMessage `json:"action"` // the parameters people confirm
	Fingerprint string          `json:"fingerprint"`
	Deadline    time.Time       `json:"deadline"`
	// For a transition: the tool that acts, the stages, who may answer, who asked.
	Tool      string   `json:"tool,omitempty"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Approvers []string `json:"approvers,omitempty"`
	Initiator string   `json:"initiator,omitempty"`
	// Distinct: whoever asked does not answer it.
	Distinct bool `json:"distinct,omitempty"`
	// Summary is what a built-in action will do, in words people check: for @publish the agent, the
	// version and what it may call.
	Summary *PublishSummary `json:"summary,omitempty"`
	// Change is what a change of a system by the connection of the owner does: only the owner of the agent answers it.
	Change *integration.Change `json:"change,omitempty"`
	// Steps are the plan of a run that makes several changes, those that are done too; the waiting ones are asked about.
	Steps []StepView `json:"steps,omitempty"`
	// scenario is the one of a question about several changes, for the titles of its steps.
	scenario []byte
}

// ObjectView is the snapshot of an object people and the UI see.
type ObjectView struct {
	ID         string                 `json:"id"`
	Agent      string                 `json:"agent"`
	Connection string                 `json:"connection"`
	Key        string                 `json:"key"`
	Title      string                 `json:"title"`
	Attrs      map[string]any         `json:"attrs"`
	State      map[string]any         `json:"state"`
	Rev        int64                  `json:"rev"`
	Fields     []object.Field         `json:"fields"`
	Schema     json.RawMessage        `json:"schema"`
	Missing    []string               `json:"missing"`
	Sources    map[string]FieldSource `json:"sources"`
	Stage      string                 `json:"stage"`
	Stages     []Stage                `json:"stages"`
	// Transitions people may start from one stage to the next.
	Transitions []TransitionView `json:"transitions"`
	// Labels and Views come from the package: the words for the object and its read-only renderings.
	Labels ObjectLabels `json:"labels"`
	Views  []ViewText   `json:"views"`
	// Actions are the scenarios people may start over the object, with when they last ran.
	Actions []ActionView `json:"actions"`
	// Preparation is the latest preparation of a transition.
	Preparation *Preparation   `json:"preparation,omitempty"`
	Members     []Member       `json:"members"`
	Artifacts   []ArtifactView `json:"artifacts"`
	Waits       []WaitView     `json:"waits"`
	// Conversations are the open ones, newest first.
	Conversations []ConversationView `json:"conversations"`
	// Base: the object is the draft of a published agent, on this version of it.
	Base       *DraftBase `json:"base,omitempty"`
	LastSeq    int64      `json:"last_seq"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

// ViewText is a view rendered over the object as it is now; Error says why it did not render.
type ViewText struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Error string `json:"error,omitempty"`
}

// renderViews renders the views of the package over the object.
func renderViews(o objectRow, cc checkContext) []ViewText {
	out := []ViewText{}
	d := cc.data(o)
	for _, v := range o.Spec.Views {
		text, err := object.RenderView(v.ID, v.Template, d)
		vt := ViewText{ID: v.ID, Title: v.Title, Text: text}
		if err != nil {
			vt.Error = err.Error()
		}
		out = append(out, vt)
	}
	return out
}

// ObjectSummary is a line of an object list.
type ObjectSummary struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Connection string     `json:"connection"`
	Title      string     `json:"title"`
	Stage      string     `json:"stage"`
	Missing    int        `json:"missing"`
	UpdatedAt  time.Time  `json:"updated_at"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

// Event is an entry of an object's event log.
type Event struct {
	Seq  int64           `json:"seq"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

// ObjectInput is the object as a conversation run sees it, under "object" of the input.
type ObjectInput struct {
	ID      string         `json:"id"`
	Title   string         `json:"title"`
	Stage   string         `json:"stage"`
	Rev     int64          `json:"rev"`
	State   map[string]any `json:"state"`
	Missing []string       `json:"missing"`
	// Frozen: the object left its first stage, the state does not change any more (state_ops are not applied).
	Frozen bool `json:"frozen,omitempty"`
	// Base: the object is the draft of a published agent; what is not in the state is as this version has it. For a
	// scenario with spec.starts it also says how the agent works now.
	Base *AgentNow `json:"base,omitempty"`
	// Files are the files of that agent with the changes made so far, for a scenario with @files.
	Files []listedFile `json:"files,omitempty"`
	// Attached are the texts people sent about the object, for a scenario with @files: a put may take one.
	Attached []FileView `json:"attached,omitempty"`
	// Links are the texts read by the addresses people gave, for a scenario with @links.
	Links []LinkRef `json:"links,omitempty"`
	// Actions are the scenarios over the object this conversation may start, for a scenario with spec.starts.
	Actions []ActionView `json:"actions,omitempty"`
	// Next is the way to the next stage as people see it, for a scenario with spec.starts: what holds it is
	// said by the core and not worked out by the model.
	Next *NextStage `json:"next,omitempty"`
	// Connections are what the package asks for and nobody connected or agreed to yet, for a scenario with @connect.
	Connections []OpenConnection `json:"connections,omitempty"`
}

// NextStage is the transition out of the current stage in the input of a conversation.
type NextStage struct {
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
	// Open: nothing holds it, the button works. Problems hold it, Notes do not.
	Open     bool     `json:"open"`
	Problems []string `json:"problems,omitempty"`
	Notes    []string `json:"notes,omitempty"`
	// Preparation is the state of the latest preparation, Reason why it ended without success.
	Preparation string `json:"preparation,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// nextStage is the first transition out of the current stage that people start; nil without one.
func (e *Engine) nextStage(ctx context.Context, o objectRow) (*NextStage, error) {
	i := slices.IndexFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.From == o.Stage && t.On == "" })
	if i < 0 {
		return nil, nil
	}
	tr := o.Spec.Transitions[i]
	tx, err := e.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cc, err := e.checkContext(ctx, tx, o)
	if err != nil {
		return nil, err
	}
	out := &NextStage{To: tr.To, Label: tr.Label, Problems: transitionProblems(o, tr, cc), Notes: transitionNotes(o, tr, cc)}
	for _, m := range cc.midway {
		out.Notes = append(out.Notes, midwayNote(m))
	}
	if tr.Requires == "complete" {
		for _, m := range object.Missing(o.Fields, o.State) {
			out.Problems = append(out.Problems, "not filled: "+m)
		}
	}
	if tr.Action == "@publish" {
		holds, err := e.draftHolds(ctx, o.ID.String())
		if err != nil {
			return nil, err
		}
		out.Problems = append(out.Problems, holds...)
	}
	out.Open = len(out.Problems) == 0
	if p, err := preparationNow(ctx, tx, o.ID); err != nil {
		return nil, err
	} else if p != nil && p.To == tr.To {
		out.Preparation, out.Reason = p.State, p.Reason
		if p.State == PrepareRunning {
			out.Open = false
		}
	}
	return out, nil
}

// OpenConnection is a connection that waits for the owner.
type OpenConnection struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// DraftBase names the version a draft of a published agent changes.
type DraftBase struct {
	Agent   string `json:"agent"`
	Version string `json:"version"`
}

func (l *agentLink) named() *DraftBase {
	if l == nil {
		return nil
	}
	return &DraftBase{Agent: l.Agent, Version: l.BaseVersion}
}

// frozen says the object left its first stage: the state went out with the transition.
func (o objectRow) frozen() bool {
	return len(o.Spec.Stages) > 0 && o.Stage != "" && o.Stage != o.Spec.Stages[0].ID
}

// appendEvent writes an event of the object in tx.
func appendEvent(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, typ string, data any) (int64, error) {
	return objectStream(objectID).append(ctx, tx, typ, data)
}

// objectRow is an object with the schema of its agent's current version.
type objectRow struct {
	ID                            uuid.UUID
	Agent, Connection, Key, Title string
	Attrs, State                  map[string]any
	Rev, LastSeq                  int64
	Stage, CreatedBy              string
	// CreatedAccount is the account that created the object; uuid.Nil before accounts and from chats.
	CreatedAccount       uuid.UUID
	CreatedAt, UpdatedAt time.Time
	ArchivedAt           *time.Time
	Spec                 ObjectSpec
	Fields               []object.Field
}

// loadObject reads an object; forUpdate locks its row in tx. The spec is the one of the version its
// connection runs on (ConnectionVersion): schema changes between versions only add fields (validate
// refuses the rest), and a version waiting for a grant does not show its transitions yet.
func (e *Engine) loadObject(ctx context.Context, q Querier, id string, forUpdate bool) (objectRow, error) {
	var o objectRow
	oid, err := uuid.Parse(id)
	if err != nil {
		return o, ErrObjectNotFound
	}
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE OF o"
	}
	var attrs, state []byte
	var created *uuid.UUID
	err = q.QueryRow(ctx, `
		SELECT o.id, o.agent, o.connection, o.key, o.title, o.attrs, o.state, o.rev, o.last_seq, o.stage, o.created_by, o.created_account,
		       o.created_at, o.updated_at, o.archived_at
		FROM objects o WHERE o.id = $1`+lock, oid).Scan(&o.ID, &o.Agent, &o.Connection, &o.Key, &o.Title, &attrs, &state,
		&o.Rev, &o.LastSeq, &o.Stage, &o.CreatedBy, &created, &o.CreatedAt, &o.UpdatedAt, &o.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrObjectNotFound
	}
	if created != nil {
		o.CreatedAccount = *created
	}
	if err != nil {
		return o, err
	}
	if o.Attrs, err = object.Decode(attrs); err != nil {
		return o, err
	}
	if o.State, err = object.Decode(state); err != nil {
		return o, err
	}
	cv, err := ConnectionVersion(ctx, q, o.Agent, o.Connection)
	if err != nil && !errors.Is(err, ErrNoVersion) {
		return o, err
	}
	sp := cv.Package.Object
	if sp == nil {
		return o, fmt.Errorf("%s: %w", o.Agent, ErrNoObjectSpec)
	}
	o.Spec = *sp
	if o.Fields, err = object.Fields(json.RawMessage(sp.Schema)); err != nil {
		return o, err
	}
	return o, nil
}

// MayTalk says whether a person of the UI who does not own the agent may talk to it through the connection: nil,
// driver.ErrForbidden, or ErrNoWebSource when nobody talks there. Creating an object and everything that starts a run
// over it ask the same: a role on the object is not enough once the agent is closed. The owner of the agent and the
// administrators are let in before it.
func (e *Engine) MayTalk(ctx context.Context, agent, connection string, p Person) error {
	return mayTalk(ctx, e.pool, agent, connection, p)
}

func mayTalk(ctx context.Context, q Querier, agent, connection string, p Person) error {
	cv, err := ConnectionVersion(ctx, q, agent, connection)
	if err != nil {
		return err
	}
	conn, ok := cv.Package.Connections[connection]
	if !ok {
		return fmt.Errorf("%s/%s: %w", agent, connection, ErrNoConnection)
	}
	sources := webSources(cv.Package, conn)
	if len(sources) == 0 {
		return fmt.Errorf("%s/%s: %w", agent, connection, ErrNoWebSource)
	}
	if cv.Mode == EffUngranted {
		return driver.ErrForbidden // without a grant only the owner of the agent talks to it
	}
	seenBy, err := seenByOf(ctx, q, agent)
	if errors.Is(err, ErrAgentNotFound) {
		return driver.ErrForbidden // of another organization
	}
	if err != nil {
		return err
	}
	for _, src := range sources {
		if conn.Triggers[src].webAllows(seenBy, p.login(), p.Groups, false) {
			return nil
		}
	}
	return driver.ErrForbidden
}

// seenByOf reads who sees the agent besides its owner.
func seenByOf(ctx context.Context, q Querier, agent string) (string, error) {
	var seenBy string
	err := q.QueryRow(ctx, `SELECT visible_to FROM agents WHERE name = $1 AND (org_id = charter_org() OR visible_to = 'installation')`, agent).Scan(&seenBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrAgentNotFound
	}
	return seenBy, err
}

// webSources are the message sources of the connection people of the UI talk through, by name.
func webSources(p Package, c Connection) []string {
	var out []string
	for _, src := range sortedNames(c.Triggers) {
		if c.Triggers[src].Receiver == ReceiverWeb && hasTrigger(p, c, "message", src) {
			out = append(out, src)
		}
	}
	return out
}

// CreateObject starts a business object of an agent with memory: object. The creator becomes its owner
// by account; the account is who started the object (the owner of an agent published from it).
func (e *Engine) CreateObject(ctx context.Context, agent, connection, title string, attrs map[string]any, who audit.Actor) (ObjectView, error) {
	title, attrs = e.mask.In(ctx).String(title), e.maskMap(ctx, attrs)
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ObjectView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cv, err := ConnectionVersion(ctx, tx, agent, connection)
	if err != nil {
		return ObjectView{}, err
	}
	id, err := e.newObjectWith(ctx, tx, cv, agent, connection, title, attrs, who)
	if err != nil {
		return ObjectView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ObjectView{}, err
	}
	return e.GetObject(ctx, id.String())
}

// newObject is newObjectWith without attributes.
func (e *Engine) newObject(ctx context.Context, tx pgx.Tx, cv ConnVersion, agent, connection, title string, who audit.Actor) (uuid.UUID, error) {
	return e.newObjectWith(ctx, tx, cv, agent, connection, title, nil, who)
}

// newObjectWith writes a new object of an agent and its owner in tx.
func (e *Engine) newObjectWith(ctx context.Context, tx pgx.Tx, cv ConnVersion, agent, connection, title string, attrs map[string]any, who audit.Actor) (uuid.UUID, error) {
	by := who.Name
	versionID, pkg := cv.VersionID, cv.Package
	if pkg.Object == nil {
		return uuid.Nil, fmt.Errorf("%s: %w", agent, ErrNoObjectSpec)
	}
	if _, ok := pkg.Connections[connection]; !ok {
		return uuid.Nil, fmt.Errorf("%s/%s: %w", agent, connection, ErrNoConnection)
	}
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		return uuid.Nil, err
	}
	stage := ""
	if len(pkg.Object.Stages) > 0 {
		stage = pkg.Object.Stages[0].ID
	}
	id := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO objects (id, agent, connection, key, title, attrs, agent_version_id, stage, created_by, created_account)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		id, agent, connection, id.String(), title, attrsJSON, versionID, stage, by, nullAccount(who.Account)); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, $2, 'owner', $2, $3)`,
		id, by, nullAccount(who.Account)); err != nil {
		return uuid.Nil, err
	}
	if _, err := appendEvent(ctx, tx, id, "object", map[string]any{"title": title, "attrs": attrs, "created_by": by}); err != nil {
		return uuid.Nil, err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectCreate, id.String(), map[string]any{"agent": agent, "connection": connection}); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func writeAudit(ctx context.Context, tx pgx.Tx, by audit.Actor, action audit.Action, target string, details any) error {
	return audit.Write(ctx, tx, by.Entry(action, target, details))
}

// nullAccount is an account for a nullable column: NULL for uuid.Nil.
func nullAccount(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// GetObject returns the snapshot of an object; LastSeq is the event the snapshot includes.
func (e *Engine) GetObject(ctx context.Context, id string) (ObjectView, error) {
	tx, err := e.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ObjectView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, id, false)
	if err != nil {
		return ObjectView{}, err
	}
	v := ObjectView{ID: o.ID.String(), Agent: o.Agent, Connection: o.Connection, Key: o.Key, Title: o.Title, Attrs: o.Attrs,
		State: o.State, Rev: o.Rev, Fields: o.Fields, Schema: json.RawMessage(o.Spec.Schema), Missing: object.Missing(o.Fields, o.State),
		Sources: map[string]FieldSource{}, Stage: o.Stage, Stages: o.Spec.Stages, Transitions: nonNilT(o.Spec.Transitions), Labels: o.Spec.Labels, Members: []Member{},
		Artifacts: []ArtifactView{}, Waits: []WaitView{}, Conversations: []ConversationView{},
		LastSeq: o.LastSeq, CreatedBy: o.CreatedBy, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, ArchivedAt: o.ArchivedAt}
	if v.Stages == nil {
		v.Stages = []Stage{}
	}
	cc, err := e.checkContext(ctx, tx, o)
	if err != nil {
		return v, err
	}
	v.Views = renderViews(o, cc)
	v.Base, _ = cc.base.(*DraftBase)
	v.Actions = actionViews(o, cc)
	v.Transitions = slices.Clone(v.Transitions)
	for i, t := range v.Transitions {
		if t.From == o.Stage {
			v.Transitions[i].Problems = transitionProblems(o, t, cc)
			v.Transitions[i].Notes = transitionNotes(o, t, cc)
			v.Transitions[i].Questions = shownQuestions(e.questionsOf(o, t, cc))
			if t.Action == ActionPublish {
				v.Transitions[i].Arguments, v.Transitions[i].Midway = cc.arguments, cc.midway
			}
		}
		if t.Prepare != nil {
			shown := *t.Prepare
			shown.Notes, shown.Questions = "", ""
			v.Transitions[i].Prepare = &shown
		}
		v.Transitions[i].Checks = ""
		v.Transitions[i].Params = ""
	}
	if v.Preparation, err = preparationNow(ctx, tx, o.ID); err != nil {
		return v, err
	}
	if v.Preparation != nil {
		if v.Preparation.Trials, err = e.trialsDone(ctx, tx, v.Preparation.TrialIDs); err != nil {
			return v, err
		}
	}

	rows, err := tx.Query(ctx, `SELECT path, rev, source, coalesce(conversation_id::text, ''), coalesce(run_id::text, ''), by, at
		FROM object_fields WHERE object_id = $1`, o.ID)
	if err != nil {
		return v, err
	}
	for rows.Next() {
		var path string
		var s FieldSource
		if err := rows.Scan(&path, &s.Rev, &s.Source, &s.ConversationID, &s.RunID, &s.By, &s.At); err != nil {
			rows.Close()
			return v, err
		}
		v.Sources[path] = s
	}
	rows.Close()

	if v.Members, err = collect(ctx, tx, `SELECT person, role, coalesce(account_id::text, '') FROM object_members
		WHERE object_id = $1 ORDER BY added_at, person`,
		func(r pgx.Rows) (Member, error) {
			var m Member
			return m, r.Scan(&m.Person, &m.Role, &m.Account)
		}, o.ID); err != nil {
		return v, err
	}
	if v.Conversations, err = collect(ctx, tx, `SELECT id::text, title, opened_by, created_at, archived_at FROM conversations
		WHERE object_id = $1 AND archived_at IS NULL ORDER BY created_at DESC`,
		func(r pgx.Rows) (ConversationView, error) {
			var c ConversationView
			return c, r.Scan(&c.ID, &c.Title, &c.OpenedBy, &c.CreatedAt, &c.ArchivedAt)
		}, o.ID); err != nil {
		return v, err
	}
	if v.Artifacts, err = collect(ctx, tx, `SELECT a.system, a.ref, a.run_id::text, a.created_at, a.kind, a.title, a.url, a.stage
		FROM artifacts a JOIN runs r ON r.id = a.run_id WHERE r.object_id = $1 ORDER BY a.created_at`,
		func(r pgx.Rows) (ArtifactView, error) {
			var a ArtifactView
			return a, r.Scan(&a.System, &a.Ref, &a.RunID, &a.CreatedAt, &a.Kind, &a.Title, &a.URL, &a.Stage)
		}, o.ID); err != nil {
		return v, err
	}
	if v.Waits, err = collect(ctx, tx, `SELECT w.id::text, w.run_id::text, d.action, d.fingerprint, w.deadline, r.scenario, d.initiator, d.summary, d.bound
		FROM waits w JOIN runs r ON r.id = w.run_id JOIN drafts d ON d.id = w.draft_id
		WHERE r.object_id = $1 AND w.state = 'open' ORDER BY w.created_at`,
		func(r pgx.Rows) (WaitView, error) {
			var w WaitView
			var scenario string
			err := r.Scan(&w.ID, &w.RunID, &w.Action, &w.Fingerprint, &w.Deadline, &scenario, &w.Initiator, &w.Summary, &w.Change)
			if to, ok := strings.CutPrefix(scenario, TransitionPrefix); ok {
				for _, t := range o.Spec.Transitions {
					if t.To == to {
						w.Tool, w.From, w.To, w.Approvers = t.Action, t.From, t.To, t.Approvers
					}
				}
			}
			return w, err
		}, o.ID); err != nil {
		return v, err
	}
	return v, nil
}

func collect[T any](ctx context.Context, tx pgx.Tx, sql string, scan func(pgx.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ObjectFilter selects objects of an agent.
type ObjectFilter struct {
	Agent, Connection string
	// Member limits the list to objects where the account has a role; uuid.Nil – every object.
	Member   uuid.UUID
	Archived bool
	// Stage limits the list to the objects on this stage; empty – any (spec 012, FR-004).
	Stage string
	// Before is the cursor: the updated_at and id of the last object of the previous page.
	Before *ObjectCursor
	Limit  int
}

// ObjectCursor points into an object list.
type ObjectCursor struct {
	UpdatedAt time.Time
	ID        string
}

// ListObjects lists objects, most recently updated first.
func (e *Engine) ListObjects(ctx context.Context, f ObjectFilter) ([]ObjectSummary, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	var beforeAt *time.Time
	beforeID := ""
	if f.Before != nil {
		beforeAt, beforeID = &f.Before.UpdatedAt, f.Before.ID
	}
	rows, err := e.pool.Query(ctx, `
		SELECT o.id::text, o.agent, o.connection, o.title, o.stage, o.state, o.updated_at, o.archived_at
		FROM objects o
		WHERE o.agent = $1 AND ($2 = '' OR o.connection = $2)
		  AND ($3::uuid IS NULL OR EXISTS (SELECT 1 FROM object_members m WHERE m.object_id = o.id AND m.account_id = $3))
		  AND (o.archived_at IS NOT NULL) = $4
		  AND ($5::timestamptz IS NULL OR (o.updated_at, o.id::text) < ($5, $6))
		  AND ($8 = '' OR o.stage = $8)
		ORDER BY o.updated_at DESC, o.id::text DESC LIMIT $7`,
		f.Agent, f.Connection, nullAccount(f.Member), f.Archived, beforeAt, beforeID, f.Limit, f.Stage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fields []object.Field
	if cv, err := ConnectionVersion(ctx, e.pool, f.Agent, f.Connection); err == nil && cv.Package.Object != nil {
		fields, _ = object.Fields(json.RawMessage(cv.Package.Object.Schema))
	}
	out := []ObjectSummary{}
	for rows.Next() {
		var s ObjectSummary
		var state []byte
		if err := rows.Scan(&s.ID, &s.Agent, &s.Connection, &s.Title, &s.Stage, &state, &s.UpdatedAt, &s.ArchivedAt); err != nil {
			return nil, err
		}
		st, err := object.Decode(state)
		if err != nil {
			return nil, err
		}
		s.Missing = len(object.Missing(fields, st))
		out = append(out, s)
	}
	return out, rows.Err()
}

// ObjectUpdate changes what people set on an object; nil leaves a part alone.
type ObjectUpdate struct {
	Title    *string
	Attrs    map[string]any
	Archived *bool
}

// UpdateObject renames, sets attributes or archives an object.
func (e *Engine) UpdateObject(ctx context.Context, id string, u ObjectUpdate, by string) (ObjectView, error) {
	return e.UpdateObjectAs(ctx, id, u, audit.System(by))
}

// UpdateObjectAs is UpdateObject with the account of who changes it, for the audit.
func (e *Engine) UpdateObjectAs(ctx context.Context, id string, u ObjectUpdate, who audit.Actor) (ObjectView, error) {
	by := who.Name
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ObjectView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if u.Archived != nil && *u.Archived {
		// an archived draft is not the draft of its agent any more; the link goes before the object is
		// locked, as every path takes them (agents, agent_drafts, objects)
		if _, err := tx.Exec(ctx, `DELETE FROM agent_drafts WHERE object_id::text = $1`, id); err != nil {
			return ObjectView{}, err
		}
	}
	o, err := e.loadObject(ctx, tx, id, true)
	if err != nil {
		return ObjectView{}, err
	}
	data := map[string]any{"by": by}
	if u.Title != nil {
		if _, err := tx.Exec(ctx, `UPDATE objects SET title = $2 WHERE id = $1`, o.ID, *u.Title); err != nil {
			return ObjectView{}, err
		}
		data["title"] = *u.Title
	}
	if u.Attrs != nil {
		merged := o.Attrs
		for k, v := range u.Attrs {
			if v == nil {
				delete(merged, k)
			} else {
				merged[k] = v
			}
		}
		b, err := json.Marshal(merged)
		if err != nil {
			return ObjectView{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE objects SET attrs = $2 WHERE id = $1`, o.ID, b); err != nil {
			return ObjectView{}, err
		}
		data["attrs"] = merged
	}
	if u.Archived != nil {
		if _, err := tx.Exec(ctx, `UPDATE objects SET archived_at = CASE WHEN $2 THEN coalesce(archived_at, now()) END WHERE id = $1`,
			o.ID, *u.Archived); err != nil {
			return ObjectView{}, err
		}
		if *u.Archived {
			if err := webhook.RevokeDraft(ctx, tx, o.ID, who); err != nil {
				return ObjectView{}, err
			}
			if err := dropSystems(ctx, tx, o.ID); err != nil {
				return ObjectView{}, err
			}
		}
		data["archived"] = *u.Archived
	}
	if _, err := appendEvent(ctx, tx, o.ID, "object", data); err != nil {
		return ObjectView{}, err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectUpdate, o.ID.String(), data); err != nil {
		return ObjectView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ObjectView{}, err
	}
	return e.GetObject(ctx, id)
}

// FieldEdit is a field people set by hand: Value null clears it, Rev is the field's rev the edit is based on.
type FieldEdit struct {
	Value json.RawMessage `json:"value"`
	Rev   int64           `json:"rev"`
}

// EditState applies people's edits to the state. An edit conflicts only when the same field changed
// after its rev: edits of other fields, by the model or by people, do not get in the way.
func (e *Engine) EditState(ctx context.Context, id string, edits map[string]FieldEdit, by string) (ObjectView, error) {
	if e.mask != nil {
		masked := make(map[string]FieldEdit, len(edits))
		for k, ed := range edits {
			ed.Value = e.mask.In(ctx).JSON(ed.Value)
			masked[k] = ed
		}
		edits = masked
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ObjectView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, id, true)
	if err != nil {
		return ObjectView{}, err
	}
	if o.ArchivedAt != nil {
		return ObjectView{}, ErrArchived
	}
	if o.frozen() {
		return ObjectView{}, ErrFrozen
	}
	known := map[string]bool{}
	for _, f := range o.Fields {
		known[f.Name] = true
	}
	names := make([]string, 0, len(edits))
	for n := range edits {
		names = append(names, n)
	}
	slices.Sort(names)
	state := o.State
	var problems []string
	for _, n := range names {
		ed := edits[n]
		if !known[n] {
			problems = append(problems, fmt.Sprintf("%q is not a field of the state", n))
			continue
		}
		var cur int64
		err := tx.QueryRow(ctx, `SELECT coalesce(max(rev), 0) FROM object_fields WHERE object_id = $1 AND (path = $2 OR starts_with(path, $3))`,
			o.ID, n, n+"/").Scan(&cur)
		if err != nil {
			return ObjectView{}, err
		}
		if cur > ed.Rev {
			return ObjectView{}, &FieldConflictError{Field: n, Rev: cur, Current: state[n]}
		}
		var v any
		if len(ed.Value) > 0 {
			if err := json.Unmarshal(ed.Value, &v); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", n, err))
				continue
			}
		}
		if v == nil {
			delete(state, n)
		} else {
			state[n] = v
		}
	}
	if len(problems) > 0 {
		return ObjectView{}, &InvalidError{Problems: problems}
	}
	if err := e.saveState(ctx, tx, o, state, names, FieldSource{Source: "person", By: by}, nil); err != nil {
		return ObjectView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ObjectView{}, err
	}
	return e.GetObject(ctx, id)
}

// saveState checks the form of a new state and stores it with the sources of the changed paths and
// a state event. The object row must be locked in tx.
func (e *Engine) saveState(ctx context.Context, tx pgx.Tx, o objectRow, state map[string]any, changed []string,
	src FieldSource, skipped []string) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if ps := object.CheckForm(json.RawMessage(o.Spec.Schema), b); len(ps) > 0 {
		return &InvalidError{Problems: ps}
	}
	if ps := e.fieldChecks(ctx, o.Fields, state, changed, o.CreatedAccount, &o); len(ps) > 0 {
		return &InvalidError{Problems: ps}
	}
	return e.writeState(ctx, tx, o, state, changed, src, skipped)
}

// writeState stores a state that is right already: saveState past its checks.
func (e *Engine) writeState(ctx context.Context, tx pgx.Tx, o objectRow, state map[string]any, changed []string,
	src FieldSource, skipped []string) error {
	if len(changed) == 0 && len(skipped) == 0 {
		return nil
	}
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	rev := o.Rev
	if len(changed) > 0 {
		rev++
		if _, err := tx.Exec(ctx, `UPDATE objects SET state = $2, rev = $3 WHERE id = $1`, o.ID, b, rev); err != nil {
			return err
		}
	}
	var conv, runID *uuid.UUID
	if src.ConversationID != "" {
		c := uuid.MustParse(src.ConversationID)
		conv = &c
	}
	if src.RunID != "" {
		r := uuid.MustParse(src.RunID)
		runID = &r
	}
	values := map[string]any{}
	for _, p := range changed {
		field, _, _ := strings.Cut(p, "/")
		if src.Source == "person" && p == field {
			// a field set by hand is one path: its collection items lose their own sources
			if _, err := tx.Exec(ctx, `DELETE FROM object_fields WHERE object_id = $1 AND starts_with(path, $2)`, o.ID, field+"/"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO object_fields (object_id, path, rev, source, conversation_id, run_id, by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (object_id, path) DO UPDATE SET rev = excluded.rev, source = excluded.source,
			    conversation_id = excluded.conversation_id, run_id = excluded.run_id, by = excluded.by, at = now()`,
			o.ID, p, rev, src.Source, conv, runID, src.By); err != nil {
			return err
		}
		values[field] = state[field]
	}
	data := map[string]any{"rev": rev, "changed": nonNil(changed), "values": values, "source": src.Source, "by": src.By,
		"missing": object.Missing(o.Fields, state)}
	if src.ConversationID != "" {
		data["conversation"] = src.ConversationID
	}
	if src.RunID != "" {
		data["run_id"] = src.RunID
	}
	if len(skipped) > 0 {
		data["skipped"] = skipped
	}
	if _, err := appendEvent(ctx, tx, o.ID, "state", data); err != nil {
		return err
	}
	if len(changed) == 0 {
		return nil
	}
	if err := e.changedUnder(ctx, tx, o, changed, src); err != nil {
		return err
	}
	return e.supersedeTransitions(ctx, tx, o.ID)
}

func nonNilT(t []TransitionView) []TransitionView {
	if t == nil {
		return []TransitionView{}
	}
	return t
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// SetMembers replaces the roles on an object. An object keeps at least one owner. A person is named
// by account or by a username that only one account has; every role written has its account.
func (e *Engine) SetMembers(ctx context.Context, id string, members []Member, who audit.Actor) (ObjectView, error) {
	by := who.Name
	owners := 0
	for _, m := range members {
		switch {
		case strings.TrimSpace(m.Person) == "" && m.Account == "":
			return ObjectView{}, &InvalidError{Problems: []string{"person or account is required"}}
		case m.Role == "owner":
			owners++
		case m.Role != "member":
			return ObjectView{}, &InvalidError{Problems: []string{fmt.Sprintf("role %q: owner or member", m.Role)}}
		}
	}
	if owners == 0 {
		return ObjectView{}, &InvalidError{Problems: []string{"an object needs an owner"}}
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ObjectView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, id, true)
	if err != nil {
		return ObjectView{}, err
	}
	if link, err := linkOf(ctx, tx, o.ID); err != nil {
		return ObjectView{}, err
	} else if link != nil {
		return ObjectView{}, &InvalidError{Problems: []string{"the draft of a published agent is seen by who may change the agent: hand the agent over instead"}}
	}
	for i := range members {
		if err := nameMember(ctx, tx, &members[i]); err != nil {
			return ObjectView{}, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM object_members WHERE object_id = $1`, o.ID); err != nil {
		return ObjectView{}, err
	}
	for _, m := range members {
		if _, err := tx.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (object_id, person) DO UPDATE SET role = excluded.role, account_id = excluded.account_id`,
			o.ID, m.Person, m.Role, by, m.Account); err != nil {
			return ObjectView{}, err
		}
	}
	if _, err := appendEvent(ctx, tx, o.ID, "members", map[string]any{"members": members, "by": by}); err != nil {
		return ObjectView{}, err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectMembers, o.ID.String(), members); err != nil {
		return ObjectView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ObjectView{}, err
	}
	return e.GetObject(ctx, id)
}

// nameMember gives a role its account and the username at this moment: by the account it names, or
// by the one account (not the service account) with the username.
func nameMember(ctx context.Context, tx pgx.Tx, m *Member) error {
	const people = `issuer <> 'charter'`
	if m.Account != "" {
		id, err := uuid.Parse(m.Account)
		if err != nil {
			return &MemberError{Code: "unknown_person", Person: m.Account}
		}
		err = tx.QueryRow(ctx, `SELECT username FROM accounts WHERE id = $1 AND `+people, id).Scan(&m.Person)
		if errors.Is(err, pgx.ErrNoRows) {
			return &MemberError{Code: "unknown_person", Person: m.Account}
		}
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM accounts WHERE username = $1 AND `+people+` LIMIT 2`, m.Person)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	switch len(ids) {
	case 0:
		return &MemberError{Code: "unknown_person", Person: m.Person}
	case 1:
		m.Account = ids[0]
		return nil
	}
	return &MemberError{Code: "ambiguous_person", Person: m.Person}
}

// OpenConversation starts a conversation about an object. Its first message is the opener template
// of the package, rendered without a model from what the state lacks.
func (e *Engine) OpenConversation(ctx context.Context, objectID, title, by string) (ConversationView, MessageView, error) {
	title = e.mask.In(ctx).String(title)
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ConversationView{}, MessageView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return ConversationView{}, MessageView{}, err
	}
	if o.ArchivedAt != nil {
		return ConversationView{}, MessageView{}, ErrArchived
	}
	name := o.Title
	if name == "" {
		name = o.Agent
	}
	text, err := object.Opener(o.Spec.Opener, object.NewOpenerData(name, o.Fields, o.State))
	if err != nil {
		e.log.Warn("opener template failed, using the plain one", "object", o.ID, "err", err)
		text, _ = object.Opener("", object.NewOpenerData(name, o.Fields, o.State))
	}
	c := ConversationView{ID: uuid.New().String(), Title: title, OpenedBy: by, CreatedAt: e.now()}
	if _, err := tx.Exec(ctx, `INSERT INTO conversations (id, object_id, title, title_auto, opened_by, created_at) VALUES ($1, $2, $3, $3 = '', $4, $5)`,
		c.ID, o.ID, c.Title, by, c.CreatedAt); err != nil {
		return ConversationView{}, MessageView{}, err
	}
	if _, err := appendEvent(ctx, tx, o.ID, "conversation", c); err != nil {
		return ConversationView{}, MessageView{}, err
	}
	m := MessageView{Conversation: c.ID, Role: "agent", Author: o.Agent, Text: text, Fields: []string{}}
	if err := tx.QueryRow(ctx, `
		INSERT INTO conversation_messages (agent, connection, conversation, role, author, text)
		VALUES ($1, $2, $3, 'agent', $1, $4) RETURNING seq, created_at`, o.Agent, o.Connection, c.ID, text).Scan(&m.Seq, &m.At); err != nil {
		return ConversationView{}, MessageView{}, err
	}
	if _, err := appendEvent(ctx, tx, o.ID, "message", m); err != nil {
		return ConversationView{}, MessageView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConversationView{}, MessageView{}, err
	}
	return c, m, nil
}

// conversationOf checks that a conversation belongs to an object.
func conversationOf(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, objectID uuid.UUID, convID string) (ConversationView, error) {
	var c ConversationView
	cid, err := uuid.Parse(convID)
	if err != nil {
		return c, ErrConversationNotFound
	}
	err = q.QueryRow(ctx, `SELECT id::text, title, opened_by, created_at, archived_at FROM conversations WHERE id = $1 AND object_id = $2`,
		cid, objectID).Scan(&c.ID, &c.Title, &c.OpenedBy, &c.CreatedAt, &c.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrConversationNotFound
	}
	return c, err
}

// UpdateConversation renames or archives a conversation.
func (e *Engine) UpdateConversation(ctx context.Context, objectID, convID string, title *string, archived *bool, by string) (ConversationView, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ConversationView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return ConversationView{}, err
	}
	if _, err := conversationOf(ctx, tx, o.ID, convID); err != nil {
		return ConversationView{}, err
	}
	if title != nil {
		if _, err := tx.Exec(ctx, `UPDATE conversations SET title = $2, title_auto = false WHERE id = $1`, convID, *title); err != nil {
			return ConversationView{}, err
		}
	}
	if archived != nil {
		if _, err := tx.Exec(ctx, `UPDATE conversations SET archived_at = CASE WHEN $2 THEN coalesce(archived_at, now()) END WHERE id = $1`,
			convID, *archived); err != nil {
			return ConversationView{}, err
		}
	}
	c, err := conversationOf(ctx, tx, o.ID, convID)
	if err != nil {
		return ConversationView{}, err
	}
	if _, err := appendEvent(ctx, tx, o.ID, "conversation", c); err != nil {
		return ConversationView{}, err
	}
	return c, tx.Commit(ctx)
}

// MessagePage selects messages of a conversation: after a seq (oldest first), before a seq (newest
// page, returned oldest first), or the newest page.
type MessagePage struct {
	Before, After int64
	Limit         int
	// Person gets their own rating on the agent's answers; empty – none.
	Person string
}

// Messages returns a page of a conversation's messages, oldest first.
func (e *Engine) Messages(ctx context.Context, objectID, convID string, p MessagePage) ([]MessageView, error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return nil, err
	}
	if _, err := conversationOf(ctx, e.pool, o.ID, convID); err != nil {
		return nil, err
	}
	return e.messagePage(ctx, o.Agent, o.Connection, convID, p)
}

func (e *Engine) messagePage(ctx context.Context, agent, connection, convID string, p MessagePage) ([]MessageView, error) {
	if p.Limit <= 0 || p.Limit > 200 {
		p.Limit = 50
	}
	order := "DESC"
	if p.After > 0 {
		order = "ASC"
	}
	rows, err := e.pool.Query(ctx, `
		SELECT `+messageColumns+`
		FROM conversation_messages
		WHERE agent = $1 AND connection = $2 AND conversation = $3
		  AND ($4 = 0 OR seq > $4) AND ($5 = 0 OR seq < $5)
		ORDER BY seq `+order+` LIMIT $6`, agent, connection, convID, p.After, p.Before, p.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MessageView{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if order == "DESC" {
		slices.Reverse(out)
	}
	if err := e.ownRatings(ctx, out, p.Person); err != nil {
		return nil, err
	}
	return out, nil
}

// ownRatings fills in the current rating a person gave each agent's answer of the page.
func (e *Engine) ownRatings(ctx context.Context, msgs []MessageView, person string) error {
	var runs []string
	for _, m := range msgs {
		if m.Role == "agent" && m.RunID != "" {
			runs = append(runs, m.RunID)
		}
	}
	if person == "" || len(runs) == 0 {
		return nil
	}
	rows, err := e.pool.Query(ctx, `
		SELECT DISTINCT ON (run_id) run_id::text, value FROM run_ratings
		WHERE run_id = ANY($1::uuid[]) AND person = $2 ORDER BY run_id, id DESC`, runs, person)
	if err != nil {
		return err
	}
	defer rows.Close()
	own := map[string]string{}
	for rows.Next() {
		var id string
		var v *int16
		if err := rows.Scan(&id, &v); err != nil {
			return err
		}
		switch {
		case v == nil:
		case *v > 0:
			own[id] = RatingUp
		default:
			own[id] = RatingDown
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range msgs {
		if msgs[i].Role == "agent" {
			msgs[i].Rating = own[msgs[i].RunID]
		}
	}
	return nil
}

// Attachments of a message: ids of the author's draft files, http(s) links, and an answer of the
// published agent the object is the draft of.
type Attachments struct {
	// Account is of the person who sends them, when the core knows it: a name alone is not one.
	Account uuid.UUID
	// Token: a token of the account sends them.
	Token bool
	// Login is as of a Person.
	Login        string
	Files, Links []string
	Quote        *QuoteRef
	// connected: the core writes the message, all that was asked for is connected.
	connected []ConnectedItem
}

func accountText(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// Say takes a person's message in a conversation about an object and starts the run that answers it.
// A repeated message_id in the same conversation returns the run of the first one. That the person may talk
const (
	saidMost  = 32_000 // characters of a message about an object; a longer text is kept as a file beside it
	saidBegin = 1_000  // characters of it left in the message
)

// beginningOf is how a long text begins, up to the end of a line.
func beginningOf(text string) string {
	n := 0
	for i := range text {
		if n++; n > saidBegin {
			text = text[:i]
			break
		}
	}
	if i := strings.LastIndexByte(text, '\n'); i > len(text)/2 {
		text = text[:i]
	}
	return strings.TrimSpace(text) + " …"
}

// to the agent is asked before (MayTalk).
func (e *Engine) Say(ctx context.Context, objectID, convID, messageID, author string, groups []string, text string, att Attachments) (runID string, seq int64, dup bool, err error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return "", 0, false, err
	}
	if o.ArchivedAt != nil {
		return "", 0, false, ErrArchived
	}
	c, err := conversationOf(ctx, e.pool, o.ID, convID)
	if err != nil {
		return "", 0, false, err
	}
	if c.ArchivedAt != nil {
		return "", 0, false, ErrArchived
	}
	cv, err := ConnectionVersion(ctx, e.pool, o.Agent, o.Connection)
	if err != nil {
		return "", 0, false, err
	}
	pkg := cv.Package
	conn, ok := pkg.Connections[o.Connection]
	if !ok {
		return "", 0, false, fmt.Errorf("%s/%s: %w", o.Agent, o.Connection, ErrNoConnection)
	}
	sources := webSources(pkg, conn)
	if len(sources) == 0 {
		return "", 0, false, fmt.Errorf("%s/%s: %w", o.Agent, o.Connection, ErrNoWebSource)
	}
	login := author
	if att.Token {
		login = att.Login
	}
	// the source that names the author, else the first: its owner is let in by any
	source := sources[max(0, slices.IndexFunc(sources, func(src string) bool { return conn.Triggers[src].allows(login, groups) }))]
	var quote *Quote
	if att.Quote != nil {
		if quote, err = e.quote(ctx, o.ID, *att.Quote); err != nil {
			return "", 0, false, err
		}
	}
	if utf8.RuneCountInString(text) > saidMost {
		// a text of an API client too long for a message: it stays beside the message, as one pasted in the UI
		if len(att.Files) >= files.PerMessage {
			return "", 0, false, &FilesError{Problems: []string{fmt.Sprintf("the text is kept as a file, and a message has at most %d", files.PerMessage)}}
		}
		f, err := e.UploadFile(ctx, Upload{ObjectID: objectID, ConversationID: convID, By: author, Name: "pasted.txt", Data: []byte(text), Pasted: true})
		if err != nil {
			return "", 0, false, err
		}
		text, att.Files = beginningOf(text), append([]string{f.ID}, att.Files...)
	}
	if err := e.reopen(ctx, o, author); err != nil {
		return "", 0, false, err
	}
	id, dup, err := e.converse(ctx, nil, driver.Incoming{Agent: o.Agent, Connection: o.Connection, Source: source,
		Conversation: c.ID, MessageID: messageID, Author: author, Account: accountText(att.Account), Token: att.Token, Groups: groups, Text: text,
		Files: att.Files, Links: att.Links}, Object{Key: o.Key, ID: o.ID.String()}, shown{quote: quote, connected: att.connected})
	if err != nil {
		return "", 0, false, err
	}
	err = e.pool.QueryRow(ctx, `SELECT seq FROM conversation_messages WHERE run_id = $1 AND role = 'user'`, id).Scan(&seq)
	return id, seq, dup, err
}

// Events returns events of an object after a seq, oldest first, and the oldest seq still kept:
// a stream that asks for events older than that has lost some and must read the snapshot again.
func (e *Engine) Events(ctx context.Context, objectID string, after int64, limit int) ([]Event, int64, error) {
	oid, err := uuid.Parse(objectID)
	if err != nil {
		return nil, 0, ErrObjectNotFound
	}
	return e.events(ctx, objectStream(oid), after, limit)
}

func (e *Engine) events(ctx context.Context, s stream, after int64, limit int) ([]Event, int64, error) {
	of, log, key := s.tables()
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	var oldest int64
	// with no events kept, the next one is the oldest a stream can get
	err := e.pool.QueryRow(ctx, `SELECT coalesce((SELECT min(seq) FROM `+log+` WHERE `+key+` = $1), last_seq + 1)
		FROM `+of+` WHERE id = $1`, s.id).Scan(&oldest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, ErrObjectNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := e.pool.Query(ctx, `SELECT seq, type, data, at FROM `+log+` WHERE `+key+` = $1 AND seq > $2
		ORDER BY seq LIMIT $3`, s.id, after, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.Seq, &ev.Type, &ev.Data, &ev.At); err != nil {
			return nil, 0, err
		}
		out = append(out, ev)
	}
	return out, oldest, rows.Err()
}

// Retention of objects. Defaults: events are kept 30 days (snapshots are the
// source of truth), an object without activity for 30 days goes to the archive, the conversations of
// an object archived 180 days ago are deleted.
const (
	EventRetention        = 30 * 24 * time.Hour
	IdleArchive           = 30 * 24 * time.Hour
	ConversationRetention = 180 * 24 * time.Hour
)

type objectCleanupArgs struct{}

func (objectCleanupArgs) Kind() string { return "charter_object_cleanup" }

type objectCleanupWorker struct {
	river.WorkerDefaults[objectCleanupArgs]
	e *Engine
}

func (w *objectCleanupWorker) Work(ctx context.Context, _ *river.Job[objectCleanupArgs]) error {
	_, err := w.e.CleanupObjects(ctx)
	return err
}

// Cleanup is what CleanupObjects did.
type Cleanup struct {
	Events, Archived, Messages, Sessions, Drafts int64
}

// CleanupObjects applies the retention of objects and drops expired login sessions.
func (e *Engine) CleanupObjects(ctx context.Context) (Cleanup, error) {
	work := ctx
	ctx = tenant.System(ctx, tenant.Cleanup) // objects and sessions of every organization
	var c Cleanup
	now := e.now()
	tag, err := e.pool.Exec(ctx, `DELETE FROM object_events WHERE at < $1`, now.Add(-EventRetention))
	if err != nil {
		return c, err
	}
	c.Events = tag.RowsAffected()
	if tag, err = e.pool.Exec(ctx, `DELETE FROM conversation_events WHERE at < $1`, now.Add(-EventRetention)); err != nil {
		return c, err
	}
	c.Events += tag.RowsAffected()
	rows, err := e.pool.Query(ctx, `SELECT id::text, org_id FROM objects WHERE archived_at IS NULL AND updated_at < $1
		AND NOT EXISTS (SELECT 1 FROM agent_drafts d WHERE d.object_id = objects.id)`, now.Add(-IdleArchive))
	if err != nil {
		return c, err
	}
	type idleObject struct {
		ID  string
		Org uuid.UUID
	}
	idle, err := pgx.CollectRows(rows, pgx.RowToStructByPos[idleObject])
	if err != nil {
		return c, err
	}
	archived := true
	for _, o := range idle {
		// archived in its organization: the event of the archive is of the object
		if _, err := e.UpdateObject(tenant.With(work, o.Org), o.ID, ObjectUpdate{Archived: &archived}, "charter"); err != nil {
			return c, err
		}
		c.Archived++
	}
	tag, err = e.pool.Exec(ctx, `
		DELETE FROM conversation_messages m USING conversations c, objects o
		WHERE m.conversation = c.id::text AND c.object_id = o.id AND o.agent = m.agent
		  AND o.archived_at < $1`, now.Add(-ConversationRetention))
	if err != nil {
		return c, err
	}
	c.Messages = tag.RowsAffected()
	said, err := e.cleanupTalks(ctx, now.Add(-TalkRetention))
	if err != nil {
		return c, err
	}
	c.Messages += said
	if tag, err = e.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < $1`, now); err != nil {
		return c, err
	}
	c.Sessions = tag.RowsAffected()
	if c.Drafts, err = e.cleanupDrafts(ctx, now); err != nil {
		return c, err
	}
	if _, err = e.pool.Exec(ctx, `DELETE FROM auth_logins WHERE created_at < $1`, now.Add(-time.Hour)); err != nil {
		return c, err
	}
	return c, nil
}

// objectInput is the object part of a conversation run's input.
func (e *Engine) objectInput(ctx context.Context, id string, scn Scenario) (*ObjectInput, error) {
	o, err := e.loadObject(ctx, e.pool, id, false)
	if err != nil {
		return nil, err
	}
	link, err := linkOf(ctx, e.pool, o.ID)
	if err != nil {
		return nil, err
	}
	var files []listedFile
	if link != nil && slices.Contains(scn.Tools, BuiltinFiles) {
		set, err := e.ReadFiles(ctx, id)
		if err != nil {
			return nil, err
		}
		files = inputFiles(set)
	}
	state := o.State
	var attached []FileView
	if slices.Contains(scn.Tools, BuiltinFiles) {
		state, _ = shortState(o.Fields, state)
		if attached, err = e.attachedFiles(ctx, o.ID); err != nil {
			return nil, err
		}
	}
	var links []LinkRef
	if slices.Contains(scn.Tools, BuiltinLinks) {
		if links, err = e.readLinks(ctx, o.ID); err != nil {
			return nil, err
		}
	}
	var actions []ActionView
	var next *NextStage
	var base *AgentNow
	if link != nil {
		base = &AgentNow{DraftBase: *link.named()}
	}
	if len(scn.Starts) > 0 {
		if base, err = e.agentNow(ctx, link); err != nil {
			return nil, err
		}
		if next, err = e.nextStage(ctx, o); err != nil {
			return nil, err
		}
		if actions, err = e.startable(ctx, o, scn.Starts); err != nil {
			return nil, err
		}
	}
	var open []OpenConnection
	if slices.Contains(scn.Tools, BuiltinConnect) {
		if open, err = e.openConnections(ctx, o.Agent, o.ID); err != nil {
			return nil, err
		}
	}
	return &ObjectInput{Connections: open, Next: next, Base: base, Files: files, Actions: actions, ID: o.ID.String(), Title: o.Title, Stage: o.Stage, Rev: o.Rev, State: state,
		Attached: attached, Links: links, Missing: object.Missing(o.Fields, o.State), Frozen: o.frozen()}, nil
}

// stateOps reads the model's operations on the object state from the output.
func stateOps(output json.RawMessage) ([]object.Op, error) {
	var o struct {
		StateOps []object.Op `json:"state_ops"`
	}
	if err := json.Unmarshal(output, &o); err != nil {
		return nil, fmt.Errorf("state_ops: %w", err)
	}
	return o.StateOps, nil
}

// baseRev is the object rev the run's input was built from.
func baseRev(input json.RawMessage) int64 {
	var in struct {
		Object *ObjectInput `json:"object"`
	}
	if json.Unmarshal(input, &in) != nil || in.Object == nil {
		return 0
	}
	return in.Object.Rev
}

// checkStateOps applies the model's operations to the current state without saving: a problem makes
// the output invalid, and the model gets one more try with it. after is the object as they leave it, nil
// when they change nothing.
func (e *Engine) checkStateOps(ctx context.Context, r runRow) (after *objectRow, problem string) {
	ops, err := stateOps(r.Output)
	if err != nil {
		return nil, err.Error()
	}
	if len(ops) == 0 {
		return nil, ""
	}
	if p := writable(r, ops); p != "" {
		return nil, p
	}
	o, err := e.loadObject(ctx, e.pool, r.Env.Object.ID, false)
	if err != nil {
		return nil, "object: " + err.Error()
	}
	w, err := e.workOf(ctx, e.pool, o.ID)
	if err != nil {
		return nil, "object: " + err.Error()
	}
	if o.frozen() {
		if touchesFiles(o.Fields, ops) {
			return nil, "state_ops: the draft was published or closed meanwhile: its files do not change at this stage"
		}
		return nil, "" // they will not be applied: nothing to check
	}
	if w.link == nil {
		ops = sameFiles(o.Fields, o.State, ops)
	}
	if p, err := changedMeanwhile(ctx, e.pool, o, ops, baseRev(r.Input), r.ID); err != nil {
		return nil, "object: " + err.Error()
	} else if p != "" {
		return nil, p
	}
	asked := ops
	ops, problems, err := takeFiles(ctx, o.Fields, ops, sentTexts(e.pool, o.ID))
	if err != nil {
		return nil, "object: " + err.Error()
	}
	if len(problems) > 0 {
		return nil, strings.Join(problems, "; ")
	}
	res, problems := object.Apply(o.Fields, o.State, ops, nil, w.text)
	if len(problems) == 0 {
		problems = falseSources(o.Fields, o.State, res.State, asked, w.text)
	}
	if len(problems) > 0 {
		return nil, strings.Join(problems, "; ")
	}
	b, _ := json.Marshal(res.State)
	if ps := object.CheckForm(json.RawMessage(o.Spec.Schema), b); len(ps) > 0 {
		return nil, "state after state_ops: " + strings.Join(ps, "; ")
	}
	if ps := twice(o.Fields, res.State); len(ps) > 0 {
		return nil, "state after state_ops: " + strings.Join(ps, "; ")
	}
	state, _, p, err := e.keepChoices(ctx, e.pool, r, o, ops, res.State)
	if err != nil {
		return nil, "object: " + err.Error()
	} else if p != "" {
		return nil, p
	}
	res.State = state
	if p := e.writesSystems(ctx, r, o, w, res.State); p != "" {
		return nil, p
	}
	if ps := e.fieldChecks(ctx, o.Fields, res.State, opFields(ops), o.CreatedAccount, &o); len(ps) > 0 {
		return nil, "state after state_ops: " + strings.Join(ps, "; ")
	}
	if ps := falseMaps(o.Fields, o.State, res.State, w.text, e.draftEvents(ctx, r, o, w)); len(ps) > 0 {
		return nil, "state after state_ops: " + strings.Join(ps, "; ")
	}
	o.State = res.State
	return &o, ""
}

// opFields are the fields the operations touch.
func opFields(ops []object.Op) []string {
	out := make([]string, 0, len(ops))
	for _, op := range ops {
		out = append(out, op.Field)
	}
	return out
}

// applyStateOps saves the model's operations in tx under the object lock. A path people changed
// after the rev the model read is left alone: people win.
func (e *Engine) applyStateOps(ctx context.Context, tx pgx.Tx, r runRow) error {
	ops, err := stateOps(r.Output)
	if err != nil || len(ops) == 0 {
		return err
	}
	o, err := e.loadObject(ctx, tx, r.Env.Object.ID, true)
	if err != nil {
		return err
	}
	if o.frozen() {
		e.log.Info("state_ops not applied: the state is frozen", "run_id", r.ID, "object", o.ID, "stage", o.Stage)
		return nil
	}
	if over, err := stepOver(ctx, tx, o.ID, r); err != nil || over {
		return err
	}
	base := baseRev(r.Input)
	rows, err := tx.Query(ctx, `SELECT path FROM object_fields WHERE object_id = $1 AND source = 'person' AND rev > $2`, o.ID, base)
	if err != nil {
		return err
	}
	held := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		held[p] = true
	}
	rows.Close()
	w, err := e.workOf(ctx, tx, o.ID)
	if err != nil {
		return err
	}
	if w.link == nil {
		ops = sameFiles(o.Fields, o.State, ops)
	}
	ops, problems, err := takeFiles(ctx, o.Fields, ops, sentTexts(tx, o.ID))
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return &InvalidError{Problems: problems}
	}
	res, problems := object.Apply(o.Fields, o.State, ops, func(p string) bool { return held[p] }, w.text)
	if len(problems) > 0 {
		return &InvalidError{Problems: problems} // checked at step 5; the state changed shape meanwhile
	}
	state, gone, problem, err := e.keepChoices(ctx, tx, r, o, ops, res.State)
	if err != nil {
		return err
	}
	if problem != "" {
		return &InvalidError{Problems: []string{problem}} // chosen since the check
	}
	for _, c := range gone {
		if _, err := tx.Exec(ctx, `DELETE FROM draft_step_choices WHERE object_id = $1 AND scenario = $2 AND step = $3`, o.ID, c.Scenario, c.Step); err != nil {
			return err
		}
	}
	res.State = state
	if err := tellSteps(ctx, tx, r, o, w, res.State); err != nil {
		return err
	}
	conv := ""
	if r.Env.Conversation != nil {
		conv = r.Env.Conversation.ID
	}
	return e.saveState(ctx, tx, o, res.State, res.Changed,
		FieldSource{Source: "conversation", ConversationID: conv, RunID: r.ID.String(), By: r.Agent}, res.Skipped)
}

// runFields lists the state paths a run changed, in the order of its operations, for its answer.
func runFields(ctx context.Context, tx pgx.Tx, objectID string, runID uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT x.p FROM object_events e, jsonb_array_elements_text(e.data -> 'changed') WITH ORDINALITY AS x(p, n)
		WHERE e.object_id = $1 AND e.type = 'state' AND e.data ->> 'run_id' = $2
		ORDER BY e.seq, x.n`, objectID, runID.String())
	if err != nil {
		return nil, err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// runEvent writes the state of a run to the log of its object or its talk, for "typing…" and its outcome.
// A run started over the object names its scenario instead of a conversation.
func runEvent(ctx context.Context, tx pgx.Tx, to stream, runID uuid.UUID, conversation, scenario, state, status, errText string) error {
	data := map[string]any{"run_id": runID.String(), "state": state}
	if conversation != "" {
		data["conversation"] = conversation
	}
	if scenario != "" {
		data["scenario"] = scenario
	}
	if status != "" {
		data["status"] = status
	}
	if errText != "" {
		data["error"] = strings.TrimPrefix(errText, validationPrefix)
	}
	_, err := to.append(ctx, tx, "run", data)
	return err
}

// ErrCloneOther means the object to clone belongs to another agent.
var ErrCloneOther = errors.New("the object to clone belongs to another agent")

// CloneObject makes a new object of the agent from another one: the state as it is, except the fields
// the schema marks with x-charter-clone (skipped or set to a value). The caller needs a role on the
// source object or the platform; the new object is the caller's.
// The API checks that the caller sees the source object before it calls: the agent of the source is
// said only to someone who sees it.
func (e *Engine) CloneObject(ctx context.Context, agent, connection, title, from string, who audit.Actor) (ObjectView, error) {
	by := who.Name
	src, err := e.loadObject(ctx, e.pool, from, false)
	if err != nil {
		return ObjectView{}, err
	}
	if src.Agent != agent {
		return ObjectView{}, ErrCloneOther
	}
	v, err := e.CreateObject(ctx, agent, connection, title, src.Attrs, who)
	if err != nil {
		return ObjectView{}, err
	}
	edits := map[string]FieldEdit{}
	for name, val := range object.CloneState(v.Fields, src.State) {
		edits[name] = FieldEdit{Value: val, Rev: v.Rev}
	}
	if len(edits) == 0 {
		return v, nil
	}
	if v, err = e.EditState(ctx, v.ID, edits, by); err != nil {
		return v, fmt.Errorf("clone %s: %w", from, err)
	}
	return v, nil
}
