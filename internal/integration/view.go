package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/secret"
)

// FreshStatus is how old a check of a replica may be to count in the status of a server.
const FreshStatus = 10 * time.Minute

// ServersView is the registry with the statuses the replicas wrote: GET /v1/integrations/servers.
type ServersView struct {
	Servers    []ServerView `json:"servers"`
	Generation int64        `json:"generation"`
	Revision   string       `json:"revision"`
	Source     string       `json:"source"`
}

// ServerView is a server with its status.
type ServerView struct {
	Name          string              `json:"name"`
	Owner         string              `json:"owner"`
	URL           string              `json:"url"`
	Refs          []string            `json:"refs"`
	Separator     string              `json:"separator"`
	Read          map[string][]string `json:"read"`
	Auth          Auth                `json:"auth"`
	Agents        []string            `json:"agents"`
	Status        StatusView          `json:"status"`
	Replicas      []ReplicaStatus     `json:"replicas"`
	FunctionsHash string              `json:"functions_hash"`
	Functions     []StatusFunction    `json:"functions"`
	Secrets       []SecretStatus      `json:"secrets"`
}

// StatusView is the worst fresh status of the replicas.
type StatusView struct {
	Status    string     `json:"status"`
	Reason    string     `json:"reason"`
	CheckedAt *time.Time `json:"checked_at"`
	Replica   string     `json:"replica"`
}

// ReplicaStatus is the last check of one replica.
type ReplicaStatus struct {
	Replica        string    `json:"replica"`
	Status         string    `json:"status"`
	Reason         string    `json:"reason"`
	CheckedAt      time.Time `json:"checked_at"`
	FallbackAgents []string  `json:"fallback_agents"`
}

// SecretStatus is the worst fresh status of a secret of a server.
type SecretStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// statusRank orders statuses from the best to the worst: a replica with an error is not hidden behind
// a neighbour that is ok.
var statusRank = map[string]int{secret.StatusOK: 0, secret.StatusUnchecked: 1, secret.StatusUnknown: 2,
	secret.StatusMissing: 3, secret.StatusError: 4}

type statusRow struct {
	kind, name string
	ReplicaStatus
	functions []byte
	hash      string
}

func loadStatuses(ctx context.Context, q querier) ([]statusRow, error) {
	rows, err := q.Query(ctx, `
		SELECT kind, name, replica, status, reason, functions, coalesce(functions_hash, ''), coalesce(fallback_agents, '{}'), checked_at
		FROM integration_status ORDER BY kind, name, replica`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []statusRow
	for rows.Next() {
		var r statusRow
		if err := rows.Scan(&r.kind, &r.name, &r.Replica, &r.Status, &r.Reason, &r.functions, &r.hash, &r.FallbackAgents,
			&r.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// worst is the worst of the fresh checks; without a fresh one the status is unknown.
func worst(rows []statusRow, now time.Time) StatusView {
	var w *statusRow
	for i := range rows {
		r := &rows[i]
		if now.Sub(r.CheckedAt) > FreshStatus {
			continue
		}
		if w == nil || statusRank[r.Status] > statusRank[w.Status] {
			w = r
		}
	}
	if w == nil {
		return StatusView{Status: secret.StatusUnknown, Reason: "no replica checked it in the last 10 minutes"}
	}
	at := w.CheckedAt
	return StatusView{Status: w.Status, Reason: w.Reason, CheckedAt: &at, Replica: w.Replica}
}

// Servers is the registry with the statuses of the replicas.
func Servers(ctx context.Context, q querier, now time.Time) (*ServersView, error) {
	snap, err := LoadSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := loadStatuses(ctx, q)
	if err != nil {
		return nil, err
	}
	by := map[string][]statusRow{}
	for _, r := range rows {
		by[r.kind+"/"+r.name] = append(by[r.kind+"/"+r.name], r)
	}
	out := &ServersView{Servers: []ServerView{}, Generation: snap.Generation, Revision: snap.Revision, Source: snap.Source}
	names := make([]string, 0, len(snap.Servers))
	for n := range snap.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		srv := snap.Servers[n]
		v := ServerView{Name: srv.Name, Owner: srv.Owner, URL: srv.URL, Refs: nonNil(srv.Refs), Separator: srv.Separator,
			Read: srv.Read, Auth: srv.Auth, Agents: nonNil(srv.Agents), Replicas: []ReplicaStatus{}, Functions: []StatusFunction{},
			Secrets: []SecretStatus{}}
		if srv.Gateway {
			v.Refs = []string{"*"}
		}
		if srv.AnyAgent {
			v.Agents = []string{"*"}
		}
		if v.Read == nil {
			v.Read = map[string][]string{}
		}
		st := by["server/"+n]
		v.Status = worst(st, now)
		var newest time.Time
		for _, r := range st {
			v.Replicas = append(v.Replicas, r.ReplicaStatus)
			// the list of the replica checked last; they are the same list unless the server changed
			if len(r.functions) > 0 && r.CheckedAt.After(newest) {
				var fns []StatusFunction
				if json.Unmarshal(r.functions, &fns) == nil {
					v.Functions, v.FunctionsHash, newest = fns, r.hash, r.CheckedAt
				}
			}
		}
		for _, name := range []string{srv.Auth.Secret, srv.Auth.Fallback} {
			if name == "" {
				continue
			}
			s := worst(by["secret/"+name], now)
			v.Secrets = append(v.Secrets, SecretStatus{Name: name, Status: s.Status, Reason: s.Reason})
			for _, r := range by["secret/"+name] {
				// the fallback agents of a replica are written on the row of its secret
				for i := range v.Replicas {
					if v.Replicas[i].Replica == r.Replica && len(r.FallbackAgents) > 0 {
						v.Replicas[i].FallbackAgents = append(v.Replicas[i].FallbackAgents, r.FallbackAgents...)
					}
				}
			}
		}
		for i := range v.Replicas {
			v.Replicas[i].FallbackAgents = nonNil(v.Replicas[i].FallbackAgents)
		}
		out.Servers = append(out.Servers, v)
	}
	return out, nil
}

// ForOwner leaves out of the view what describes the registry of the installation: the server and
// the line of the file behind a missing function, the fallback key. The owner of an agent sees what
// the agent declares, sees and misses; the platform keeps the registry.
func (v *AccessView) ForOwner() *AccessView {
	out := *v
	out.Scenarios = make([]ScenarioAccess, len(v.Scenarios))
	for i, s := range v.Scenarios {
		s.Missing = slices.Clone(s.Missing)
		s.Read = slices.Clone(s.Read)
		for k := range s.Missing {
			s.Missing[k].Server, s.Missing[k].Hint = "", ""
		}
		out.Scenarios[i] = s
	}
	out.FallbackKey = []FallbackKeyView{}
	return &out
}

// AccessView is what an agent declares, sees and misses: GET /v1/integrations/access.
type AccessView struct {
	Agent       string            `json:"agent"`
	Version     string            `json:"version"`
	Scenarios   []ScenarioAccess  `json:"scenarios"`
	Grants      []GrantView       `json:"grants"`
	FallbackKey []FallbackKeyView `json:"fallback_key"`
	Denials7d   []DenialView      `json:"denials_7d"`
}

// ScenarioAccess is the breakdown of one scenario.
type ScenarioAccess struct {
	Scenario string              `json:"scenario"`
	Declared []string            `json:"declared"`
	Visible  map[string][]string `json:"visible"`
	// Read are the declared functions that only read, by the registry of the installation: the scheme
	// of a node tells reading from changing by it (spec 012). A function of a server not connected is not here.
	Read                []string        `json:"read"`
	Missing             []MissingAccess `json:"missing"`
	ActsWithoutApproval []ActWithout    `json:"acts_without_approval"`
}

// MissingAccess is a declared function the agent does not see, with the line of the file that would
// give it.
type MissingAccess struct {
	Function string `json:"function"`
	Server   string `json:"server,omitempty"`
	Reason   string `json:"reason"`
	Hint     string `json:"hint,omitempty"`
	// System says that the function goes by the connection of the owner to a system.
	System bool `json:"system,omitempty"`
}

// GrantView is an access of the agent, valid while the ref still leads to its server.
type GrantView struct {
	Access
	Valid bool `json:"valid"`
}

// FallbackKeyView is a server whose key of the agent is the fallback one on some replicas.
type FallbackKeyView struct {
	Server   string   `json:"server"`
	Replicas []string `json:"replicas"`
}

// DenialView is a refused call of the last 7 days.
type DenialView struct {
	At       time.Time `json:"at"`
	RunID    *string   `json:"run_id"`
	Scenario string    `json:"scenario"`
	Function string    `json:"function"`
	Via      string    `json:"via"`
	Reason   string    `json:"reason"`
}

// ErrNoAgent is an agent without a published version.
var ErrNoAgent = errors.New("no published version of the agent")

// AgentAccess is the breakdown of one agent over the registry of now.
func AgentAccess(ctx context.Context, q querier, agent string, now time.Time) (*AccessView, error) {
	var version string
	var raw []byte
	err := q.QueryRow(ctx, `SELECT version, package FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL
		ORDER BY applied_at DESC LIMIT 1`, agent).Scan(&version, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoAgent
	}
	if err != nil {
		return nil, err
	}
	a, err := DecodeAgent(agent, version, raw)
	if err != nil {
		return nil, err
	}
	snap, err := LoadSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	out := &AccessView{Agent: agent, Version: version, Scenarios: []ScenarioAccess{}, Grants: []GrantView{},
		FallbackKey: []FallbackKeyView{}, Denials7d: []DenialView{}}
	for _, s := range a.Scenarios {
		out.Scenarios = append(out.Scenarios, scenarioAccess(snap.With(a.Systems), access.AgentOf(ctx, agent), s))
	}
	for _, g := range snap.Access {
		if g.Agent != agent || !access.AgentOf(ctx, agent).Default() {
			continue
		}
		srv, ok := snap.Resolve(g.Ref)
		out.Grants = append(out.Grants, GrantView{Access: g, Valid: ok && srv.Name == g.Server})
	}
	sort.Slice(out.Grants, func(i, j int) bool {
		x, y := out.Grants[i], out.Grants[j]
		return x.Server+"/"+x.Ref+"/"+x.Function < y.Server+"/"+y.Ref+"/"+y.Function
	})
	if out.FallbackKey, err = fallbackKey(ctx, q, snap, access.AgentOf(ctx, agent), now); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT at, run_id::text, scenario, coalesce(data ->> 'function', ''), coalesce(data ->> 'via', ''), coalesce(data ->> 'reason', '')
		FROM journal_events WHERE kind = 'tool.denied' AND agent = $1 AND at > $2 ORDER BY at DESC LIMIT 200`,
		agent, now.Add(-7*24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DenialView
		if err := rows.Scan(&d.At, &d.RunID, &d.Scenario, &d.Function, &d.Via, &d.Reason); err != nil {
			return nil, err
		}
		out.Denials7d = append(out.Denials7d, d)
	}
	return out, rows.Err()
}

// scenarioAccess is the breakdown of a scenario: its tools and, for the action path, its action.
func scenarioAccess(snap *Snapshot, key access.AgentKey, s PublishedScenario) ScenarioAccess {
	agent := key.Name
	sa := ScenarioAccess{Scenario: s.Name, Declared: []string{}, Visible: map[string][]string{PathLoop: {}, PathAction: {}},
		Read: []string{}, Missing: []MissingAccess{}, ActsWithoutApproval: []ActWithout{}}
	for _, t := range s.Tools {
		if !strings.HasPrefix(t, "@") && !slices.Contains(sa.Declared, t) {
			sa.Declared = append(sa.Declared, t)
		}
	}
	for _, a := range s.Acting() {
		if !slices.Contains(sa.Declared, a.Function) {
			sa.Declared = append(sa.Declared, a.Function)
		}
	}
	sort.Strings(sa.Declared)
	for _, t := range sa.Declared {
		ref, fn := SplitTool(t)
		if fn == "*" {
			continue // a pattern names what a server lists: the screen of the server shows them
		}
		if ref == "script" {
			// a package script runs on a runner of a pool of the agent, no server serves it; what it reads
			// through an integration is the access of the owner (spec 019), shown with the integration
			if len(snap.PoolsOfFunction(key, slices.Contains(s.Integrated, fn), false)) > 0 {
				sa.Visible[PathLoop] = append(sa.Visible[PathLoop], t)
				sa.Read = append(sa.Read, t)
			} else {
				sa.Missing = append(sa.Missing, MissingAccess{Function: t, Reason: ReasonNoPool,
					Hint: fmt.Sprintf("add %s to the agents of a pool in scripts.pools", agent)})
			}
			continue
		}
		inTools := slices.Contains(s.Tools, t)
		if snap.BySystem(key, "", ref, fn) {
			// by the connection of the owner: no line of the file gives it
			y := snap.SystemOf(key, ref)
			if y != nil && y.Functions[fn].Effect == EffectRead {
				sa.Read = append(sa.Read, t)
			}
			path := PathLoop
			if s.acts(t) {
				path = PathAction
			}
			if reason := snap.SystemReason(key, "", ref, fn, path); reason != "" {
				sa.Missing = append(sa.Missing, MissingAccess{Function: t, Reason: reason, System: true})
			} else {
				sa.Visible[path] = append(sa.Visible[path], t)
			}
			continue
		}
		loop, act := snap.Visible(key, ref, fn, PathLoop), snap.Visible(key, ref, fn, PathAction)
		if inTools && loop.Reason == "" {
			sa.Visible[PathLoop] = append(sa.Visible[PathLoop], t)
		}
		if act.Reason == "" {
			sa.Visible[PathAction] = append(sa.Visible[PathAction], t)
		}
		srv := loop.Server
		if srv == nil {
			srv = act.Server
		}
		if srv != nil && srv.IsRead(ref, fn) {
			sa.Read = append(sa.Read, t)
		}
		// missing: the path the scenario needs the function on does not see it
		need := loop
		if s.acts(t) {
			need = act
		}
		if need.Reason != "" {
			m := MissingAccess{Function: t, Reason: need.Reason}
			if need.Server != nil {
				m.Server = need.Server.Name
			}
			m.Hint = hint(agent, ref, fn, m.Server, need, s.acts(t))
			sa.Missing = append(sa.Missing, m)
		}
	}
	for _, a := range s.Acting() {
		if a.Approval {
			continue
		}
		ref, fn := SplitTool(a.Function)
		g, ok := snap.Grant(key, ref, fn)
		sa.ActsWithoutApproval = append(sa.ActsWithoutApproval, ActWithout{Scenario: s.Name, Function: a.Function,
			DeniedByApprovalRequired: ok && g.Approval == ApprovalRequired})
	}
	return sa
}

// hint is the line of the integrations file that gives the function, or what else to do.
func hint(agent, ref, fn, server string, v Visibility, action bool) string {
	switch v.Reason {
	case ReasonNotConnected:
		return fmt.Sprintf("no server serves %s: add one to mcp_servers with refs: [%s]", ref, ref)
	case ReasonNotInAgents:
		return fmt.Sprintf("add %s to agents of the server %s", agent, server)
	case ReasonAccessInvalid:
		return fmt.Sprintf("the access names the server %s, %s leads to %s now: move the access to server: %s", v.GrantedServer, ref, server, server)
	}
	via := ViaLoop
	if action {
		via = ViaAction
	}
	return fmt.Sprintf("access: {agent: %s, server: %s, ref: %s, functions: [%s], via: %s}", agent, server, ref, fn, via)
}

// fallbackKey are the servers whose key of the agent is the fallback one, by replica.
func fallbackKey(ctx context.Context, q querier, snap *Snapshot, key access.AgentKey, now time.Time) ([]FallbackKeyView, error) {
	agent := key.Name
	rows, err := q.Query(ctx, `
		SELECT name, array_agg(replica ORDER BY replica) FROM integration_status
		WHERE kind = 'secret' AND $1 = ANY(fallback_agents) AND checked_at > $2 GROUP BY name`, agent, now.Add(-FreshStatus))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bySecret := map[string][]string{}
	for rows.Next() {
		var name string
		var replicas []string
		if err := rows.Scan(&name, &replicas); err != nil {
			return nil, err
		}
		bySecret[name] = replicas
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []FallbackKeyView{}
	for _, srv := range snap.Servers {
		if r, ok := bySecret[srv.Auth.Secret]; ok && srv.Admits(key) {
			out = append(out, FallbackKeyView{Server: srv.Name, Replicas: r})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
	return out, nil
}

// EventsQuery filters the tool events: GET /v1/integrations/events.
type EventsQuery struct {
	Agent  string
	Kinds  []string
	Since  time.Time
	Cursor string
	Limit  int
}

// EventView is one tool event.
type EventView struct {
	ID       int64           `json:"id"`
	At       time.Time       `json:"at"`
	Kind     string          `json:"kind"`
	RunID    *string         `json:"run_id"`
	Agent    string          `json:"agent"`
	Scenario string          `json:"scenario"`
	Data     json.RawMessage `json:"data"`
}

// EventsPage is a page of events, the newest first.
type EventsPage struct {
	Events     []EventView `json:"events"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// MaxEvents is the largest page of events.
const MaxEvents = 200

// ErrBadQuery is a filter the core cannot read.
var ErrBadQuery = errors.New("bad query")

// Events reads the tool events, the newest first, a page after the cursor.
func Events(ctx context.Context, q querier, f EventsQuery) (*EventsPage, error) {
	if f.Limit <= 0 || f.Limit > MaxEvents {
		f.Limit = MaxEvents
	}
	for _, k := range f.Kinds {
		if !strings.HasPrefix(k, "tool.") {
			return nil, fmt.Errorf("%w: kind %q is not a tool event", ErrBadQuery, k)
		}
	}
	// the cursor is the last event of the page before: (at, id), newest first
	at, id := time.Now().Add(time.Hour), int64(1<<62)
	if f.Cursor != "" {
		var err error
		if at, id, err = decodeCursor(f.Cursor); err != nil {
			return nil, fmt.Errorf("%w: cursor", ErrBadQuery)
		}
	}
	rows, err := q.Query(ctx, `
		SELECT id, at, kind, run_id::text, agent, scenario, data FROM journal_events
		WHERE kind LIKE 'tool.%' AND ($1 = '' OR agent = $1) AND (cardinality($2::text[]) = 0 OR kind = ANY($2))
		  AND at >= $3 AND (at, id) < ($4, $5)
		ORDER BY at DESC, id DESC LIMIT $6`, f.Agent, nonNil(f.Kinds), f.Since, at, id, f.Limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &EventsPage{Events: []EventView{}}
	for rows.Next() {
		var e EventView
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &e.RunID, &e.Agent, &e.Scenario, &e.Data); err != nil {
			return nil, err
		}
		page.Events = append(page.Events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Events) > f.Limit {
		page.Events = page.Events[:f.Limit]
		last := page.Events[f.Limit-1]
		page.NextCursor = encodeCursor(last.At, last.ID)
	}
	return page, nil
}

func encodeCursor(at time.Time, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "," + strconv.FormatInt(id, 10)))
}

func decodeCursor(c string) (time.Time, int64, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, 0, err
	}
	ts, n, ok := strings.Cut(string(b), ",")
	if !ok {
		return time.Time{}, 0, errors.New("no id")
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, 0, err
	}
	id, err := strconv.ParseInt(n, 10, 64)
	return at, id, err
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// SecretView is a secret of the registry, or a db value no secret names yet: never its value.
type SecretView struct {
	Name       string     `json:"name"`
	Owner      string     `json:"owner"`
	Backend    string     `json:"backend"`
	Ref        string     `json:"ref"`
	Origin     string     `json:"origin"`
	Servers    []string   `json:"servers"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
	CheckedAt  *time.Time `json:"checked_at"`
	UpdatedBy  string     `json:"updated_by,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	ValueSetBy string     `json:"value_set_by,omitempty"`
	ValueSetAt *time.Time `json:"value_set_at,omitempty"`
}

// Secrets lists the secrets of the registry with their worst fresh status and the db values with who
// set them; a db value no secret names is listed by its name, without an owner.
func Secrets(ctx context.Context, q querier, now time.Time) ([]SecretView, error) {
	snap, err := LoadSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := loadStatuses(ctx, q)
	if err != nil {
		return nil, err
	}
	by := map[string][]statusRow{}
	for _, r := range rows {
		if r.kind == "secret" {
			by[r.name] = append(by[r.name], r)
		}
	}
	values, err := secret.ListValues(ctx, q)
	if err != nil {
		return nil, err
	}
	valueOf := map[string]secret.ValueMeta{}
	for _, v := range values {
		valueOf[v.Name] = v
	}
	updated := map[string][2]any{}
	urows, err := q.Query(ctx, `SELECT name, updated_by, updated_at FROM integration_secrets`)
	if err != nil {
		return nil, err
	}
	for urows.Next() {
		var n, who string
		var at time.Time
		if err := urows.Scan(&n, &who, &at); err != nil {
			urows.Close()
			return nil, err
		}
		updated[n] = [2]any{who, at}
	}
	urows.Close()
	out := []SecretView{}
	named := map[string]bool{}
	for _, sec := range snap.Secrets {
		r, _ := secret.ParseRef(sec.Ref)
		v := SecretView{Name: sec.Name, Owner: sec.Owner, Backend: r.Backend, Ref: sec.Ref, Origin: sec.Origin, Servers: []string{}}
		for _, srv := range snap.Servers {
			if srv.Auth.Secret == sec.Name || srv.Auth.Fallback == sec.Name {
				v.Servers = append(v.Servers, srv.Name)
			}
		}
		sort.Strings(v.Servers)
		st := worst(by[sec.Name], now)
		v.Status, v.Reason, v.CheckedAt = st.Status, st.Reason, st.CheckedAt
		if u, ok := updated[sec.Name]; ok {
			at := u[1].(time.Time)
			v.UpdatedBy, v.UpdatedAt = u[0].(string), &at
		}
		if r.Backend == secret.BackendDB && !r.Template {
			if m, ok := valueOf[r.Path]; ok {
				at := m.SetAt
				v.ValueSetBy, v.ValueSetAt = m.SetBy, &at
				named[r.Path] = true
			}
		}
		out = append(out, v)
	}
	for _, m := range values {
		if named[m.Name] {
			continue
		}
		at := m.SetAt
		out = append(out, SecretView{Name: m.Name, Backend: secret.BackendDB, Ref: secret.BackendDB + ":" + m.Name, Servers: []string{},
			Status: secret.StatusUnchecked, Reason: "no secret of the registry names this value", ValueSetBy: m.SetBy, ValueSetAt: &at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
