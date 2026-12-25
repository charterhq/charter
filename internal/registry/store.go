package registry

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/charterhq/charter/internal/entitlement"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/run"
)

var (
	// ErrNotFound means there is no such agent in the scope: missing and unseen are one answer.
	ErrNotFound = errors.New("not found")
	// ErrOffPlatform means the platform switched the agent off: only the platform switches it on.
	ErrOffPlatform = errors.New("the platform holds the agent: only the platform changes its switch")
	// ErrStopped means a pause over a stop: a stopped agent is started first.
	ErrStopped = errors.New("the agent is stopped: start it before pausing")
)

// Store reads and changes agents within a scope.
type Store struct {
	Pool *pgxpool.Pool
	// Points ask the entitlements of what the store changes (spec 021); nil allows everything.
	Points *entitlement.Points
}

// seen is the condition on agent a for a scope, as access.AgentSeen: $1 the organization, $2 the
// owners (NULL for the platform: every agent of the organization).
const seen = `(a.org_id = $1::uuid AND ($2::uuid[] IS NULL OR a.owner_id = ANY($2::uuid[])))`

// agentRow is the JSON of an agent a with its owner o and its latest version lv (agentFrom).
const agentRow = `jsonb_build_object(
	'name', a.name, 'team', a.team,
	'owner', jsonb_build_object('id', a.owner_id, 'name', o.username),
	'version', lv.version, 'digest', lv.digest, 'source_object', lv.source_object,
	'description', coalesce(lv.package -> 'agent' -> 'spec' ->> 'description', ''),
	'alias', a.alias, 'color', a.color,
	'switches', coalesce((SELECT jsonb_agg(jsonb_build_object('connection', s.connection, 'state', s.state,
		'reason', s.reason, 'changed_by', s.changed_by, 'changed_at', s.changed_at))
		FROM switches s WHERE s.agent = a.name), '[]'::jsonb))`

// agentFrom joins an agent a with its owner o and its latest version lv.
const agentFrom = `agents a JOIN accounts o ON o.id = a.owner_id
	LEFT JOIN LATERAL (SELECT v.version, v.digest, v.source_object, v.package FROM agent_versions v
	                   WHERE v.agent = a.name AND v.applied_at IS NOT NULL ORDER BY v.applied_at DESC LIMIT 1) lv ON true`

// SwitchInfo is a switch of an agent as people see it: who switched and why.
type SwitchInfo struct {
	Connection string    `json:"connection"`
	State      string    `json:"state"`
	Reason     string    `json:"reason"`
	ChangedBy  string    `json:"changed_by"`
	ChangedAt  time.Time `json:"changed_at"`
}

// Row is an agent as GET /v1/agents gives it before its activity: who it is, its latest version, its
// switches and how its connections run.
type Row struct {
	Name  string `json:"name"`
	Team  string `json:"team"`
	Owner struct {
		ID   uuid.UUID `json:"id"`
		Name string    `json:"name"`
	} `json:"owner"`
	Version      *string               `json:"version"`
	Digest       *string               `json:"digest"`
	SourceObject *uuid.UUID            `json:"source_object"`
	Description  string                `json:"description,omitempty"`
	Alias        string                `json:"alias"`
	Color        string                `json:"color"`
	Switches     []SwitchInfo          `json:"switches"`
	Connections  []run.ConnectionState `json:"connections"`
}

// SwitchStates are the switches of the agent as AgentState reads them.
func (r Row) SwitchStates() []Switch {
	out := make([]Switch, len(r.Switches))
	for i, s := range r.Switches {
		out[i] = Switch{Connection: s.Connection, State: s.State}
	}
	return out
}

// ConnectionNames are the names of the connections of its latest version.
func (r Row) ConnectionNames() []string {
	out := make([]string, len(r.Connections))
	for i, c := range r.Connections {
		out[i] = c.Name
	}
	return out
}

func scopeArgs(scope access.Scope) (uuid.UUID, any) {
	if scope.Admin() {
		return scope.Org(), nil
	}
	owners := scope.Owners()
	if owners == nil {
		owners = []uuid.UUID{}
	}
	return scope.Org(), owners
}

// List is the agents the scope sees, by name; owner narrows them to one owner (the platform's filter).
// The same number of queries for one agent or many.
func (s *Store) List(ctx context.Context, scope access.Scope, owner *uuid.UUID) ([]Row, error) {
	org, owners := scopeArgs(scope)
	var doc []byte
	err := s.Pool.QueryRow(ctx, `
		SELECT coalesce(jsonb_agg(`+agentRow+` ORDER BY a.name), '[]'::jsonb)
		FROM `+agentFrom+`
		WHERE `+seen+` AND ($3::uuid IS NULL OR a.owner_id = $3)`, org, owners, owner).Scan(&doc)
	if err != nil {
		return nil, err
	}
	var rows []Row
	if err := json.Unmarshal(doc, &rows); err != nil {
		return nil, err
	}
	if err := s.withConnections(ctx, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// withConnections adds to the agents how each connection runs: declared, effective, pending
// (run.ConnectionStatesFor: the same queries for one agent or many).
func (s *Store) withConnections(ctx context.Context, rows []Row) error {
	names := make([]string, len(rows))
	for i, a := range rows {
		names[i] = a.Name
	}
	states, err := run.ConnectionStatesFor(ctx, s.Pool, names)
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].Connections = states[rows[i].Name]
	}
	return nil
}

// ConnectionStates are the connections of agent and how each runs.
func (s *Store) ConnectionStates(ctx context.Context, agent string) ([]run.ConnectionState, error) {
	return run.ConnectionStates(ctx, s.Pool, agent)
}

// PublishedStates are the connections of a package about to be published and how each would run.
func (s *Store) PublishedStates(ctx context.Context, agent string, stored []byte) ([]run.ConnectionState, error) {
	return run.PublishedStates(ctx, s.Pool, agent, stored)
}

// Get is one agent the scope sees.
func (s *Store) Get(ctx context.Context, scope access.Scope, name string) (Row, error) {
	org, owners := scopeArgs(scope)
	var doc []byte
	err := s.Pool.QueryRow(ctx, `SELECT `+agentRow+` FROM `+agentFrom+`
		WHERE a.name = $3 AND `+seen, org, owners, name).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNotFound
	}
	if err != nil {
		return Row{}, err
	}
	rows := make([]Row, 1)
	if err := json.Unmarshal(doc, &rows[0]); err != nil {
		return Row{}, err
	}
	if err := s.withConnections(ctx, rows); err != nil {
		return Row{}, err
	}
	return rows[0], nil
}

// Visible says whether the scope sees agent name: ErrNotFound when not.
func (s *Store) Visible(ctx context.Context, scope access.Scope, name string) error {
	return Visible(ctx, s.Pool, scope, name)
}

// Visible says, in q, whether the scope sees agent name: ErrNotFound when not.
func Visible(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, scope access.Scope, name string) error {
	org, owners := scopeArgs(scope)
	var ok bool
	err := q.QueryRow(ctx, `SELECT true FROM agents a WHERE a.name = $3 AND `+seen, org, owners, name).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// Hold is what a switch does to an agent: on, paused (new runs do not start, begun ones finish) or off
// (stopped: new runs do not start, begun ones are cut).
type Hold int

const (
	HoldOn Hold = iota
	HoldPaused
	HoldOff
)

// HoldOf is the hold of a state of a switch.
func HoldOf(state string) Hold {
	switch {
	case strings.HasPrefix(state, "off_"):
		return HoldOff
	case strings.HasPrefix(state, "paused_"):
		return HoldPaused
	}
	return HoldOn
}

// Switch sets the switch of an agent (connection "" means the whole agent) for the scope: the platform
// writes paused_platform or off_platform, the owner paused_owner or off_owner. What the platform holds
// only the platform changes (ErrOffPlatform); a pause over a stop is ErrStopped – the switch goes on →
// paused → off, and back only through on. An agent out of the scope is ErrNotFound, before any state.
func (s *Store) Switch(ctx context.Context, scope access.Scope, agent, connection string, hold Hold, by audit.Actor, reason string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	org, owners := scopeArgs(scope)
	var ok bool
	err = tx.QueryRow(ctx, `SELECT true FROM agents a WHERE a.name = $3 AND `+seen+` FOR UPDATE`, org, owners, agent).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	cur := "on"
	err = tx.QueryRow(ctx, `SELECT state FROM switches WHERE agent = $1 AND connection = $2`, agent, connection).Scan(&cur)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// the owner changes nothing the platform holds: an owner's stop over the platform's would turn it
	// into off_owner, which the owner then starts
	if !scope.Admin() && strings.HasSuffix(cur, "_platform") {
		return ErrOffPlatform
	}
	if hold == HoldPaused && HoldOf(cur) == HoldOff {
		return ErrStopped
	}
	who := "_owner"
	if scope.Admin() {
		who = "_platform"
	}
	state := map[Hold]string{HoldOn: "on", HoldPaused: "paused" + who, HoldOff: "off" + who}[hold]
	if err := writeSwitch(ctx, tx, agent, connection, state, by, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Transfer hands agent to another account. In the same transaction the snapshot of integrations is
// read again on every replica (an agent of the service account reaches the functions of "*", an
// agent of an owner does not). Grants of the agent and the owner's switch stay.
func (s *Store) Transfer(ctx context.Context, agent string, to uuid.UUID, by audit.Actor) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var from, org uuid.UUID
	// an agent of the organization of the work, not one shared with it
	err = tx.QueryRow(ctx, `SELECT owner_id, org_id FROM agents WHERE name = $1 AND org_id = charter_org() FOR UPDATE`, agent).Scan(&from, &org)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var exists bool
	// an account of another organization is no account here: the same answer as one that is not there
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organization_members m JOIN agents a ON a.org_id = m.org_id
		WHERE a.name = $2 AND m.account_id = $1)`, to, agent).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNoAccount
	}
	if from == to {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE agents SET owner_id = $2 WHERE name = $1`, agent, to); err != nil {
		return err
	}
	// the former owner keeps no role on the objects of the agent: the agent is not theirs any more
	if _, err := tx.Exec(ctx, `DELETE FROM object_members WHERE account_id = $1
		AND object_id IN (SELECT id FROM objects WHERE agent = $2)`, from, agent); err != nil {
		return err
	}
	// the draft of the agent goes with it: whoever had a role on it loses it, a publication is the new owner's;
	// its trials go, they show what was read with the accesses of the former one
	if _, err := tx.Exec(ctx, `
		WITH d AS (SELECT object_id FROM agent_drafts WHERE agent = $1 AND org_id = charter_org() FOR UPDATE),
		     o AS (UPDATE objects SET created_account = $2 WHERE id IN (SELECT object_id FROM d) RETURNING id),
		     tried AS (DELETE FROM trials WHERE object_id IN (SELECT object_id FROM d)),
		     gone AS (DELETE FROM object_members WHERE object_id IN (SELECT object_id FROM d) AND account_id IS DISTINCT FROM $2)
		INSERT INTO object_members (object_id, person, role, added_by, account_id)
		SELECT o.id, a.username, 'owner', $3, a.id FROM o, accounts a WHERE a.id = $2
		ON CONFLICT (object_id, person) DO NOTHING`, agent, to, by.Name); err != nil {
		return err
	}
	// accesses to integrations were entered by the former owner with their keys: the new one enters theirs
	if _, err := tx.Exec(ctx, `
		WITH gone AS (DELETE FROM integration_accesses WHERE agent = $1 RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'acc-' || id || '-%' FROM gone)`, agent); err != nil {
		return err
	}
	// connections to systems too. The row stays, revoked: without it the agent would go on by an access the
	// platform gave it in the file, and the new owner has not agreed to that
	// the state of the registry before the connections, as who changes a key does
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		WITH gone AS (UPDATE system_connections SET state = 'revoked', check_reason = '', owner_account = $2, functions = '{}', schemas = '{}', draft = NULL, waiting = NULL,
		    fields = '{}', acts_as = '', held_reason = '', key_id = NULL, key_rev = key_rev + 1 WHERE agent = $1 AND org_id = charter_org() RETURNING id::text)
		DELETE FROM secret_values WHERE name LIKE ANY (SELECT 'sys-' || id || '-%' FROM gone)`, agent, to); err != nil {
		return err
	}
	// the webhooks go on, or the systems that send events would stop: the new owner is told to change the keys
	if _, err := tx.Exec(ctx, `UPDATE webhooks SET transferred_at = now() WHERE agent = $1 AND org_id = charter_org() AND key_mode IS NOT NULL`, agent); err != nil {
		return err
	}
	// the channels the former owner proved are theirs: the new one proves those they see
	if _, err := tx.Exec(ctx, `DELETE FROM connection_places WHERE agent = $1 AND org_id = charter_org()`, agent); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1`); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.AgentTransfer, agent, map[string]any{"from": from, "to": to, "org": org}).In(org)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ErrNoAccount means the account to hand an agent to does not exist.
var ErrNoAccount = errors.New("no such account")

// Exists says whether an agent of that name exists, whoever owns it: in the organization of the work,
// or shared by the default organization (its name is taken everywhere).
func (s *Store) Exists(ctx context.Context, name string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE name = $1
		AND (org_id = charter_org() OR visible_to = 'installation'))`, name).Scan(&ok)
	return ok, err
}

// Audit writes a row of the audit log about an agent.
func (s *Store) Audit(ctx context.Context, by audit.Actor, action audit.Action, agent string, details any) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, by.Entry(action, agent, details)) })
}

// LatestPackages are the packages of the latest versions of the agents named that the scope sees, by
// agent: one query to cut the names to the scope, then run.LatestPackages.
func (s *Store) LatestPackages(ctx context.Context, scope access.Scope, names []string) (map[string]run.Package, error) {
	org, owners := scopeArgs(scope)
	rows, err := s.Pool.Query(ctx, `SELECT a.name FROM agents a WHERE a.name = ANY($3) AND `+seen, org, owners, names)
	if err != nil {
		return nil, err
	}
	seenNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return run.LatestPackages(ctx, s.Pool, seenNames)
}

// Latest is the stored package of the latest version of agent name, its number and digest; the
// scope's sight is checked first: an agent it does not see is ErrNotFound.
func (s *Store) Latest(ctx context.Context, scope access.Scope, name string) (json.RawMessage, string, string, error) {
	if err := s.Visible(ctx, scope, name); err != nil {
		return nil, "", "", err
	}
	var pkg json.RawMessage
	var version, digest string
	err := s.Pool.QueryRow(ctx, `SELECT package, version, digest FROM agent_versions
		WHERE agent = $1 AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`, name).Scan(&pkg, &version, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", "", ErrNotFound
	}
	return pkg, version, digest, err
}

// StageCount is how many objects of an agent stand on a stage (archived ones not counted).
type StageCount struct {
	ID      string `json:"id"`
	Objects int    `json:"objects"`
}

// ObjectStages are the stages of the objects of agent name with how many stand on each, by stage; the
// scope's sight is checked in the query: an agent it does not see has none.
func (s *Store) ObjectStages(ctx context.Context, scope access.Scope, name string) ([]StageCount, error) {
	org, owners := scopeArgs(scope)
	rows, err := s.Pool.Query(ctx, `
		SELECT o.stage, count(*) FROM objects o JOIN agents a ON a.name = o.agent
		WHERE o.agent = $3 AND o.archived_at IS NULL AND `+seen+`
		GROUP BY o.stage ORDER BY o.stage`, org, owners, name)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (StageCount, error) {
		var c StageCount
		return c, r.Scan(&c.ID, &c.Objects)
	})
	if out == nil {
		out = []StageCount{}
	}
	return out, err
}

// ErrNoObject means the latest version of the agent has no object: there is no life of it to count.
var ErrNoObject = errors.New("the agent has no object")

// Flow is the life of the object of agent name over period (run.Flow) in the order of the stages of its
// latest version; the scope's sight is checked first.
func (s *Store) Flow(ctx context.Context, scope access.Scope, name, period string) (run.FlowDoc, error) {
	raw, _, _, err := s.Latest(ctx, scope, name)
	if err != nil {
		return run.FlowDoc{}, err
	}
	var p run.Package
	if err := json.Unmarshal(raw, &p); err != nil {
		return run.FlowDoc{}, err
	}
	if p.Object == nil {
		return run.FlowDoc{}, ErrNoObject
	}
	order := make([]string, len(p.Object.Stages))
	for i, st := range p.Object.Stages {
		order[i] = st.ID
	}
	return run.Flow(ctx, s.Pool, name, order, period)
}
