package publish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The settings of an agent (spec 026). A setting that lives in the package changes only by a new version
// of the package: one place of one file and the number, nothing else. People see that version before it is
// made (PreviewSettings) and it is written only while it is still what they saw (SaveSettings).

// The places the settings change; the list is closed.
const (
	FieldStatus        = "status"
	FieldShadowChannel = "channels.shadow"
)

// SettingChange is a new value of a place of a connection.
type SettingChange struct {
	Connection string `json:"connection"`
	Field      string `json:"field"`
	Value      string `json:"value"`
}

// Need is what keeps a connection out of the live mode and whom to ask: the platform for a function or an
// approval, the owner of the agent for a channel (a code proves it), an administrator for the rest.
type Need struct {
	Connection string `json:"connection"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Reason     string `json:"reason,omitempty"`
	Ask        string `json:"ask,omitempty"`
}

// Kinds of Need besides those of integration.LiveNeed.
const (
	NeedReplyChannel  = "reply_channel"
	NeedShadowChannel = "shadow_channel"
	NeedIdentity      = "identity"
	NeedChat          = "chat"
	NeedTalkers       = "talkers"
	NeedBuiltin       = "builtin"
)

// ChangedLine is a place of a file a change moves.
type ChangedLine struct {
	Path string `json:"path"`
	draft.Line
}

// Effect is a connection that starts to run another way, or on more than it was granted (Takes: the
// fields of the surface that waited for a grant and come with the change).
type Effect struct {
	Connection string   `json:"connection"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Takes      []string `json:"takes"`
}

// SettingsPlan is what a change of the settings does. Version is "" when no file changes: only the grant
// does. Problem is why it cannot be saved as it is; the lines are still those to change by hand.
type SettingsPlan struct {
	Base     string            `json:"base"`
	Version  string            `json:"version"`
	Files    []ChangedLine     `json:"files"`
	Effects  []Effect          `json:"effects"`
	Needs    []Need            `json:"needs"`
	Warnings []string          `json:"warnings"`
	Problem  *run.PublishError `json:"-"`
	Digest   string            `json:"digest"`

	current run.CurrentPackage
	files   []run.PublishFile
	loaded  Loaded
	next    run.Package
	changes map[string]map[string]string // connection, field, value
	owner   uuid.UUID
	team    string
}

// SettingsBy is who changes the settings.
type SettingsBy struct {
	Actor audit.Actor
	// Admin gives what an administrator gives; else it is the account of the owner of the agent.
	Admin bool
}

// ErrNotOwner means the agent is not the caller's (any more).
var ErrNotOwner = errors.New("not found")

func refuse(code, format string, args ...any) *run.PublishError {
	return &run.PublishError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// PreviewSettings says what the changes do, writing nothing.
func (p *Publisher) PreviewSettings(ctx context.Context, agent, base string, changes []SettingChange, by SettingsBy) (*SettingsPlan, error) {
	plan, err := p.planFiles(ctx, p.Pool, agent, base, changes, by, FetchDry)
	if err != nil {
		return nil, err
	}
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return plan, p.planEffects(ctx, tx, agent, plan, by)
}

// SaveSettings makes the version the preview showed and grants what it needs, in one transaction. digest
// is the preview's: another result is digest_mismatch. "" is for a connection turned off, which is over by
// then (run.Engine.TurnOff) and only leaves the package to say so.
func (p *Publisher) SaveSettings(ctx context.Context, agent, base string, changes []SettingChange, digest string, by SettingsBy) (*SettingsPlan, error) {
	// skills are read from git before the row of the agent is locked
	plan, err := p.planFiles(ctx, p.Pool, agent, base, changes, by, FetchKeep)
	if err != nil {
		return nil, err
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() FOR UPDATE`, agent); err != nil {
		return nil, err
	}
	now, err := run.CurrentOf(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	if now.ID != plan.current.ID {
		return nil, refuse("base_changed", "%s %s was published meanwhile: look at the change over it again", agent, now.Version)
	}
	if plan.owner, plan.team, err = ownerOf(ctx, tx, agent, by); err != nil {
		return nil, err
	}
	if err := p.planEffects(ctx, tx, agent, plan, by); err != nil {
		return nil, err
	}
	switch {
	case plan.Problem != nil:
		return nil, plan.Problem
	case digest != "" && digest != plan.Digest:
		return nil, refuse("digest_mismatch", "what would be saved is not what was shown: look at it again")
	}
	if err := p.Points.Managed(ctx, tenant.Org(ctx)); err != nil {
		return nil, refuse("entitlement_denied", "%s", err)
	}
	version := plan.current.ID
	if plan.Version != "" {
		id, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: agent, Team: plan.team, OwnerID: plan.owner}, plan.Version,
			registry.SettingsSHA+plan.Base, plan.loaded.Source, plan.loaded.Stored,
			registry.Origin{PublishedBy: by.Actor.Name, Files: plan.loaded.Files, Points: p.Points})
		if err != nil {
			return nil, registryErr(err)
		}
		if version, err = uuid.Parse(id); err != nil {
			return nil, err
		}
		places := []string{}
		for _, c := range changes {
			places = append(places, c.Connection+"."+c.Field)
		}
		if err := audit.Write(ctx, tx, by.Actor.Entry(audit.PackagePublish, agent,
			map[string]any{"version": plan.Version, "base": plan.current.ID, "settings": places})); err != nil {
			return nil, err
		}
	}
	for _, conn := range sortedKeys(plan.changes) {
		ch := plan.changes[conn]
		if ch[FieldStatus] == run.ConnActive {
			err = run.GrantLiveTx(ctx, tx, agent, conn, version, plan.next, by.Actor)
		} else if _, ok := ch[FieldShadowChannel]; ok {
			err = run.GrantPlaceTx(ctx, tx, agent, conn, version, plan.next, by.Actor)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := run.PromoteSystems(ctx, tx, agent); err != nil {
		return nil, err
	}
	return plan, tx.Commit(ctx)
}

// ownerOf is the owner and the team of the agent; ErrNotOwner for a caller who may not change it.
func ownerOf(ctx context.Context, q run.Querier, agent string, by SettingsBy) (uuid.UUID, string, error) {
	var owner uuid.UUID
	var team string
	err := q.QueryRow(ctx, `SELECT owner_id, team FROM agents WHERE name = $1 AND org_id = charter_org()`, agent).Scan(&owner, &team)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !by.Admin && (by.Actor.Account == uuid.Nil || owner != by.Actor.Account) {
		return uuid.Nil, "", ErrNotOwner
	}
	return owner, team, err
}

// planFiles makes the files of the new version and loads them as a package.
func (p *Publisher) planFiles(ctx context.Context, q run.Querier, agent, base string, changes []SettingChange, by SettingsBy, fetch Fetch) (*SettingsPlan, error) {
	if len(changes) == 0 {
		return nil, refuse("field_unknown", "no change is named")
	}
	plan := &SettingsPlan{Files: []ChangedLine{}, Effects: []Effect{}, Needs: []Need{}, Warnings: []string{}, changes: map[string]map[string]string{}}
	var err error
	if plan.owner, plan.team, err = ownerOf(ctx, q, agent, by); err != nil {
		return nil, err
	}
	if plan.current, err = run.CurrentOf(ctx, q, agent); err != nil {
		return nil, err
	}
	cur := plan.current
	plan.Base = cur.Version
	if base != cur.Version {
		return nil, refuse("base_changed", "%s %s was published meanwhile: look at the change over it again", agent, cur.Version)
	}
	for _, c := range changes {
		conn, ok := cur.Package.Connections[c.Connection]
		switch {
		case !ok:
			return nil, refuse("field_unknown", "the package has no connection %q", c.Connection)
		case c.Field == FieldStatus && c.Value != run.ConnActive && c.Value != run.ConnShadow:
			return nil, refuse("field_unknown", "status is active or shadow")
		case c.Field == FieldShadowChannel && (strings.TrimSpace(c.Value) == "" || len(c.Value) > 200):
			return nil, refuse("field_unknown", "%s is the id of a channel", c.Field)
		case c.Field != FieldStatus && c.Field != FieldShadowChannel:
			return nil, refuse("field_unknown", "%q is not changed in the settings", c.Field)
		}
		if plan.changes[c.Connection] == nil {
			plan.changes[c.Connection] = map[string]string{}
		}
		if _, twice := plan.changes[c.Connection][c.Field]; twice {
			return nil, refuse("field_unknown", "%s of %s is there twice", c.Field, conn.Name)
		}
		plan.changes[c.Connection][c.Field] = c.Value
	}
	plan.next = cur.Package
	same := true
	for name, ch := range plan.changes {
		c := cur.Package.Connections[name]
		if v, ok := ch[FieldStatus]; ok && v != c.Status {
			same = false
		}
		if v, ok := ch[FieldShadowChannel]; ok && v != c.Channels["shadow"] {
			same = false
		}
	}
	if same {
		return plan, nil // the package says it already: only a grant may change
	}
	if len(cur.Files) == 0 {
		plan.Problem = cur.Editable
		if plan.Problem == nil {
			plan.Problem = refuse("no_files", "the files of %s %s are not kept: publish it once again", agent, cur.Version)
		}
		// where the place is by the rules of a package, for people to change it themselves
		for _, c := range changes {
			plan.Files = append(plan.Files, ChangedLine{Path: "connections/" + c.Connection + ".yml", Line: draft.Line{After: c.Field + ": " + c.Value}})
		}
		plan.next = withChanges(cur.Package, plan.changes)
		return plan, nil
	}
	if err := p.edit(plan, changes); err != nil {
		var pe *run.PublishError
		if !errors.As(err, &pe) {
			return nil, err
		}
		plan.Problem, plan.next = pe, withChanges(cur.Package, plan.changes)
		return plan, nil
	}
	if cur.Editable != nil {
		// the number of the version, the last line, is the business of the repository
		plan.Files = plan.Files[:len(plan.Files)-1]
		plan.Problem, plan.Version, plan.next = cur.Editable, "", withChanges(cur.Package, plan.changes)
		return plan, nil
	}
	pub := plan.publication(agent, by)
	if plan.loaded, err = p.load(ctx, plan.files, fetch, plan.owner, pub); err != nil {
		var pe *run.PublishError
		if !errors.As(err, &pe) {
			return nil, err
		}
		if len(cur.Package.Skills) > 0 && len(pe.Problems) == 0 {
			pe = refuse("skills_unavailable", "%s", pe.Msg)
		} else {
			pe = &run.PublishError{Code: "invalid_package", Msg: pe.Msg, Problems: pe.Problems}
		}
		plan.Problem, plan.next = pe, withChanges(cur.Package, plan.changes)
		return plan, nil
	}
	plan.next = run.Package{}
	if err := json.Unmarshal(plan.loaded.Stored, &plan.next); err != nil {
		return nil, err
	}
	plan.Warnings = append(plan.Warnings, plan.loaded.Warnings...)
	return plan, nil
}

func (plan *SettingsPlan) publication(agent string, by SettingsBy) run.Publication {
	return run.Publication{Settings: true, Owner: plan.owner, Platform: by.Admin, Base: plan.current.ID, BaseAgent: agent,
		BaseFiles: plan.current.Files, By: by.Actor.Name, ByAccount: by.Actor.Account}
}

// withChanges is a package with the changes on it, for what they do when no version is made.
func withChanges(p run.Package, changes map[string]map[string]string) run.Package {
	conns := map[string]run.Connection{}
	for name, c := range p.Connections {
		if v, ok := changes[name][FieldStatus]; ok {
			c.Status = v
		}
		if v, ok := changes[name][FieldShadowChannel]; ok {
			channels := map[string]string{"shadow": v}
			for k, ch := range c.Channels {
				if k != "shadow" {
					channels[k] = ch
				}
			}
			c.Channels = channels
		}
		conns[name] = c
	}
	p.Connections = conns
	return p
}

// edit puts the changes and the next number into the files of the current version, each in its place.
func (p *Publisher) edit(plan *SettingsPlan, changes []SettingChange) error {
	fsys, err := Files(plan.current.Files)
	if err != nil {
		return err
	}
	src, problems := pkg.Load(fsys)
	if problems != nil {
		return refuse("invalid_package", "the files of %s do not load any more: %s", plan.current.Version, problems[0].String())
	}
	files := slices.Clone(plan.current.Files)
	set := func(path string, keys []string, value string) error {
		i := slices.IndexFunc(files, func(f run.PublishFile) bool { return f.Path == path })
		if i < 0 {
			return refuse("edit_unsupported", "%s is not among the files of the version", path)
		}
		content, line, err := draft.SetField(files[i].Content, keys, value)
		if errors.Is(err, draft.ErrUnsupported) {
			return refuse("edit_unsupported", "%s: %s", path, err)
		}
		if err != nil {
			return refuse("invalid_package", "%s: %s", path, err)
		}
		if line != nil {
			files[i].Content, files[i].Base = content, false
			plan.Files = append(plan.Files, ChangedLine{Path: path, Line: *line})
		}
		return nil
	}
	for _, c := range changes {
		conn := src.Connections[c.Connection]
		if conn == nil {
			return refuse("field_unknown", "the package has no connection %q", c.Connection)
		}
		if err := set(conn.File, append([]string{"spec"}, strings.Split(c.Field, ".")...), c.Value); err != nil {
			return err
		}
	}
	// the package calls itself active before a connection of it may be: a line of its own, which people see
	if st := src.Agent.Metadata.Status; plan.turnsOn() && st != "" && st != "active" {
		if err := set(draft.AgentFile, []string{"metadata", "status"}, "active"); err != nil {
			return err
		}
	}
	next, err := draft.NextVersion("", plan.current.Taken)
	if err != nil {
		return refuse("edit_unsupported", "the next version: %s", err)
	}
	if err := set(draft.AgentFile, []string{"metadata", "version"}, next); err != nil {
		return err
	}
	plan.Version, plan.files = next, files
	return nil
}

// planEffects says how the connections run after the change and what keeps it from being saved.
func (p *Publisher) planEffects(ctx context.Context, tx pgx.Tx, agent string, plan *SettingsPlan, by SettingsBy) error {
	plan.Effects, plan.Needs = []Effect{}, []Need{}
	if plan.Version != "" && plan.Problem == nil {
		if _, err := p.check(ctx, tx, plan.loaded, plan.publication(agent, by)); err != nil {
			var pe *run.PublishError
			if !errors.As(err, &pe) {
				return err
			}
			plan.Problem = pe
		}
	}
	grants, err := run.Grants(ctx, tx, agent)
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(plan.next.Connections) {
		cv, err := run.ConnectionVersion(ctx, tx, agent, name)
		if err != nil {
			return err
		}
		g, ch := grants[name], plan.changes[name]
		surface := run.SurfaceOf(plan.next, name)
		e := Effect{Connection: name, From: cv.Mode, To: cv.Mode, Takes: []string{}}
		if ch[FieldStatus] == run.ConnActive {
			e.To = run.EffActive
			if g != nil {
				e.Takes = append(e.Takes, run.Outside(surface, g.Surface)...)
			}
			needs, err := p.needs(ctx, tx, agent, name, plan.current.Stored, plan.next, g, by)
			if err != nil {
				return err
			}
			plan.Needs = append(plan.Needs, needs...)
		} else {
			if g != nil && ch[FieldStatus] == run.ConnShadow {
				off := *g
				off.Mode, off.OffByOwner = run.GrantShadow, true
				g = &off
			}
			if v, ok := ch[FieldShadowChannel]; ok {
				if ok, err := channelAllowed(ctx, tx, agent, v, g, by); err != nil {
					return err
				} else if !ok && plan.Problem == nil {
					plan.Problem = refuse("not_confirmed", "the channel %s is not confirmed: the core sends a code there first", v)
				}
				if g != nil && run.WithinButPlace(surface, g.Surface) {
					moved := *g
					moved.Surface.ShadowChannel = v
					g = &moved
				}
			}
			mode, pending := run.Effective(plan.next, name, g)
			if g == nil || !slices.ContainsFunc(pending, func(f string) bool { return f != "mode" }) {
				e.To = mode
			} else if ch[FieldStatus] == run.ConnShadow {
				e.To = run.EffShadow // an earlier version goes on running, in shadow
			}
		}
		if e.From != e.To || len(e.Takes) > 0 {
			plan.Effects = append(plan.Effects, e)
		}
	}
	if plan.Problem == nil && plan.turnsOn() && !by.Admin {
		var who string
		if err := tx.QueryRow(ctx, `SELECT o.live_by FROM organizations o WHERE o.id = charter_org()`).Scan(&who); err != nil {
			return err
		}
		if who == "admin" {
			plan.Problem = refuse("live_by_admin", "the administrators of the organization turn agents live")
		}
	}
	if plan.Problem == nil && len(plan.Needs) > 0 {
		plan.Problem = refuse("needs_admin", "the platform has not allowed all of it yet")
	}
	plan.Digest = plan.digest()
	return nil
}

func (plan *SettingsPlan) turnsOn() bool {
	for _, ch := range plan.changes {
		if ch[FieldStatus] == run.ConnActive {
			return true
		}
	}
	return false
}

// digest covers all a person sees and the whole compiled package: a skill that changed at its source
// meanwhile makes another version than the one shown.
func (plan *SettingsPlan) digest() string {
	b, _ := json.Marshal([]any{plan.current.ID, plan.Version, plan.loaded.Source, plan.loaded.Stored, plan.Files, plan.Effects, plan.Needs})
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// channelAllowed says whether the agent may write to a channel: an administrator says so, it is in the
// grant already, or its owner proved it by a code. A connection without a grant writes nowhere but to a
// proved one, whoever asks.
func channelAllowed(ctx context.Context, q run.Querier, agent, channel string, g *run.Grant, by SettingsBy) (bool, error) {
	if g != nil && (by.Admin || channel == g.Surface.ShadowChannel || channel == g.Surface.Reply) {
		return true, nil
	}
	return run.PlaceConfirmed(ctx, q, agent, channel)
}

// Needs are what a connection of the current version lacks to be turned live by the caller.
func (p *Publisher) Needs(ctx context.Context, agent, conn string, cur run.CurrentPackage, g *run.Grant, by SettingsBy) ([]Need, error) {
	out, err := p.needs(ctx, p.Pool, agent, conn, cur.Stored, cur.Package, g, by)
	return append([]Need{}, out...), err
}

// needs are what a connection lacks to be turned live by the owner of its agent. An administrator gives
// the surface themselves; the functions of the systems are the platform's to allow for anyone, and a call
// without an access is refused as it is made.
func (p *Publisher) needs(ctx context.Context, q run.Querier, agent, conn string, stored json.RawMessage, next run.Package, g *run.Grant, by SettingsBy) ([]Need, error) {
	if by.Admin {
		return nil, nil
	}
	var out []Need
	add := func(kind, name, reason, ask string) {
		out = append(out, Need{Connection: conn, Kind: kind, Name: name, Reason: reason, Ask: ask})
	}
	s := run.SurfaceOf(next, conn)
	var was run.Surface
	if g != nil {
		was = g.Surface
	}
	scenarios := next.ScenariosOf(conn)
	published, err := integration.DecodeAgent(agent, "", stored) // the settings change no scenario
	if err != nil {
		return nil, err
	}
	enabled := slices.DeleteFunc(published.Scenarios, func(x integration.PublishedScenario) bool { return !slices.Contains(scenarios, x.Name) })
	if snap := p.installation(ctx).Registry; snap != nil {
		for _, n := range snap.With(published.Systems).LiveNeeds(access.AgentOf(ctx, agent), enabled) {
			add(n.Kind, n.Function, n.Reason, n.Ask)
		}
	}
	for _, a := range s.Actions {
		if strings.HasPrefix(a.Function, "@") && !slices.ContainsFunc(was.Actions, func(w run.SurfaceAction) bool {
			return w.Scenario == a.Scenario && w.Function == a.Function
		}) {
			add(NeedBuiltin, a.Function, "", "")
		}
	}
	for kind, ch := range map[string]string{NeedReplyChannel: s.Reply, NeedShadowChannel: s.ShadowChannel} {
		if ch == "" {
			continue
		}
		ok, err := channelAllowed(ctx, q, agent, ch, g, by)
		if err != nil {
			return nil, err
		}
		if !ok {
			add(kind, ch, "", "")
		}
	}
	for _, id := range s.Identities {
		if !slices.Contains(was.Identities, id) {
			add(NeedIdentity, id, "", "")
		}
	}
	// chats and people: whatever goes past what an administrator let in
	for _, src := range s.Sources {
		if src.Kind != "chat" && src.Kind != run.ReceiverWeb {
			continue // an event or a call: its owner holds the key
		}
		within := s
		within.Sources = []run.SurfaceSource{src}
		if slices.Contains(run.Outside(within, was), "sources") {
			kind := NeedChat
			if src.Kind == run.ReceiverWeb {
				kind = NeedTalkers
			}
			add(kind, src.Source, "", "")
		}
	}
	slices.SortFunc(out, func(a, b Need) int { return strings.Compare(a.Kind+"\x00"+a.Name, b.Kind+"\x00"+b.Name) })
	return out, nil
}
