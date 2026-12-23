package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// serviceAccount is the service account in SQL: who grants when no person does.
const serviceAccount = `(SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')`

// GrantPublished grants the connections of a version the platform published (agentd apply, a
// publication by the platform through the API): live to a connection that declares active, shadow to
// one in shadow, on the surface of this version. A paused connection keeps what it had, and so does one
// already granted on this very version: the same version published again changes no mode. A connection
// its owner turned off stays in shadow. A grant that was there keeps its reply_redirect; a new one may
// redirect, as every launch could before grants. A publication from an object never comes here:
// @publish grants nothing.
func GrantPublished(ctx context.Context, tx pgx.Tx, agent string, versionID uuid.UUID, stored []byte, by audit.Actor) error {
	var p Package
	if err := json.Unmarshal(stored, &p); err != nil {
		return fmt.Errorf("decode package: %w", err)
	}
	grants, err := Grants(ctx, tx, agent)
	if err != nil {
		return err
	}
	for _, name := range sortedNames(p.Connections) {
		g := grants[name]
		if g != nil && g.VersionID == versionID.String() {
			continue
		}
		mode := GrantShadow
		switch p.Connections[name].Status {
		case ConnPaused:
			continue
		case ConnActive:
			if g == nil || !g.OffByOwner {
				mode = GrantLive
			}
		}
		if err := writeGrant(ctx, tx, agent, name, newGrant{version: versionID, mode: mode, redirect: true, surface: SurfaceOf(p, name),
			off: g != nil && g.OffByOwner}, by); err != nil {
			return err
		}
	}
	return nil
}

// newGrant is a grant to write. redirect is for a connection without one, unless setRedirect.
type newGrant struct {
	version               uuid.UUID
	mode                  string
	redirect, setRedirect bool
	surface               Surface
	off                   bool
}

func writeGrant(ctx context.Context, tx pgx.Tx, agent, connection string, g newGrant, by audit.Actor) error {
	surface, err := json.Marshal(g.surface)
	if err != nil {
		return err
	}
	var approver *uuid.UUID
	if by.Account != uuid.Nil {
		approver = &by.Account
	}
	keep := `connection_live.reply_redirect`
	if g.setRedirect {
		keep = `excluded.reply_redirect`
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO connection_live (agent, connection, version_id, mode, reply_redirect, surface, approved_by, approved_at, off_by_owner)
		VALUES ($1, $2, $3, $4, $5, $6, coalesce($7, `+serviceAccount+`), now(), $8)
		ON CONFLICT (agent, connection, org_id) DO UPDATE SET version_id = excluded.version_id, mode = excluded.mode,
			reply_redirect = `+keep+`, surface = excluded.surface, approved_by = excluded.approved_by, approved_at = now(),
			off_by_owner = excluded.off_by_owner`,
		agent, connection, g.version, g.mode, g.redirect, surface, approver, g.off); err != nil {
		return err
	}
	if err := PromoteSystems(ctx, tx, agent); err != nil {
		return err
	}
	return audit.Write(ctx, tx, by.Entry(audit.ConnectionLive, agent,
		map[string]any{"connection": connection, "version_id": g.version, "mode": g.mode}))
}

var (
	// ErrVersionMismatch means a grant names a version that is not the latest one of the agent.
	ErrVersionMismatch = errors.New("not the latest version of the agent: grant the version that waits")
	// ErrNoGrant means the connection has no grant to revoke.
	ErrNoGrant = errors.New("the connection has no grant")
)

// GrantRequest is what the platform grants a connection: the version that waits (its number), the
// mode and whether a launch may send the answer elsewhere.
type GrantRequest struct {
	Version       string `json:"version"`
	Mode          string `json:"mode"`
	ReplyRedirect bool   `json:"reply_redirect"`
}

// GrantConnection grants a connection of agent on the latest version: its surface, the mode asked.
// Another version is ErrVersionMismatch: a grant is given on what people saw.
func (e *Engine) GrantConnection(ctx context.Context, agent, connection string, req GrantRequest, by audit.Actor) (ConnVersion, error) {
	if req.Mode == "" {
		req.Mode = GrantLive
	}
	if req.Mode != GrantLive && req.Mode != GrantShadow {
		return ConnVersion{}, fmt.Errorf("mode is live or shadow: %w", ErrBadGrant)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return ConnVersion{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAgent(ctx, tx, agent); err != nil {
		return ConnVersion{}, err
	}
	var id uuid.UUID
	var version string
	err = tx.QueryRow(ctx, `SELECT id, version FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL
		ORDER BY applied_at DESC LIMIT 1 FOR UPDATE`, agent).Scan(&id, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ConnVersion{}, fmt.Errorf("%s: %w", agent, ErrNoVersion)
	}
	if err != nil {
		return ConnVersion{}, err
	}
	if req.Version != version {
		return ConnVersion{}, fmt.Errorf("%s waits, not %s: %w", version, req.Version, ErrVersionMismatch)
	}
	p, err := packageOf(ctx, tx, id)
	if err != nil {
		return ConnVersion{}, err
	}
	if _, ok := p.Connections[connection]; !ok {
		return ConnVersion{}, fmt.Errorf("%s/%s: %w", agent, connection, ErrNoConnection)
	}
	before, err := ConnectionVersion(ctx, tx, agent, connection)
	if err != nil {
		return ConnVersion{}, err
	}
	was := before.Mode
	// an administrator who grants live by hand answers for it: the switch of the owner is lifted
	off := req.Mode != GrantLive && before.Grant != nil && before.Grant.OffByOwner
	if err := writeGrant(ctx, tx, agent, connection, newGrant{version: id, mode: req.Mode, redirect: req.ReplyRedirect, setRedirect: true,
		surface: SurfaceOf(p, connection), off: off}, by); err != nil {
		return ConnVersion{}, err
	}
	cv, err := ConnectionVersion(ctx, tx, agent, connection)
	if err != nil {
		return ConnVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConnVersion{}, err
	}
	if was == EffActive && cv.Mode != EffActive {
		_, err = e.cutLive(ctx, agent, connection, by)
	}
	return cv, err
}

// lockAgent takes the row of an agent first, as a publication does: a grant and a publication of one
// agent go one after the other.
func lockAgent(ctx context.Context, tx pgx.Tx, agent string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 FOR UPDATE`, agent)
	return err
}

// TurnOff takes a connection out of the live mode for the owner of its agent: its grant becomes a grant
// of shadow on the same version and surface, whatever the package declares, and what its live runs would
// still do is cut (cutLive). It needs no version, so nothing about the package keeps it from working.
// false – the connection was not granted live.
func (e *Engine) TurnOff(ctx context.Context, agent, connection string, by audit.Actor) (bool, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAgent(ctx, tx, agent); err != nil {
		return false, err
	}
	var version uuid.UUID
	err = tx.QueryRow(ctx, `UPDATE connection_live SET mode = $3, off_by_owner = true
		WHERE agent = $1 AND connection = $2 AND org_id = charter_org() AND NOT off_by_owner RETURNING version_id`,
		agent, connection, GrantShadow).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // no grant: nothing of it is live; or off already
	}
	if err != nil {
		return false, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.ConnectionLive, agent,
		map[string]any{"connection": connection, "version_id": version, "mode": GrantShadow, "off_by_owner": true})); err != nil {
		return false, err
	}
	if err := PromoteSystems(ctx, tx, agent); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	_, err = e.cutLive(ctx, agent, connection, by)
	return true, err
}

// cutLive ends what the live runs of a connection that is live no more would still do: the runs asking
// the model now are cut, open approvals closed. A run between its steps ends at its next one; a call
// already sent to another system is not taken back. It returns how many approvals it closed.
func (e *Engine) cutLive(ctx context.Context, agent, connection string, by audit.Actor) (int, error) {
	if _, err := e.cancelRunning(ctx, []string{agent}, connection, by, "the connection is no longer live", true); err != nil {
		return 0, err
	}
	return e.CancelWaits(ctx, agent, connection, by.Name)
}

// ErrBadGrant means the grant asked for is not one.
var ErrBadGrant = errors.New("bad grant")

// RevokeConnection takes the grant of a connection away: it runs in shadow on the journal only, and
// its runs asking the model are cut and its
// open waits are closed as after a switch. It returns how many waits it closed.
func (e *Engine) RevokeConnection(ctx context.Context, agent, connection string, by audit.Actor) (int, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAgent(ctx, tx, agent); err != nil {
		return 0, err
	}
	var mode string
	err = tx.QueryRow(ctx, `DELETE FROM connection_live WHERE agent = $1 AND connection = $2 RETURNING mode`, agent, connection).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoGrant
	}
	if err != nil {
		return 0, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.ConnectionRevoke, agent, map[string]any{"connection": connection})); err != nil {
		return 0, err
	}
	if err := PromoteSystems(ctx, tx, agent); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	if mode != GrantLive {
		return e.CancelWaits(ctx, agent, connection, by.Name) // runs in shadow go on: they do nothing outside
	}
	return e.cutLive(ctx, agent, connection, by)
}

// ConnectionState is a connection of an agent as the platform and its owner see it: what the latest
// version declares, how it runs and what waits for a grant.
type ConnectionState struct {
	Name      string   `json:"name"`
	Declared  string   `json:"declared"`
	Effective string   `json:"effective"`
	Pending   []string `json:"pending"`
	// Version is the version the connection runs on.
	Version string `json:"version,omitempty"`
	// ReplyRedirect is whether a launch may send the answer elsewhere: the grant's, true without one
	// (what a first grant gives). A grant from the UI passes it back as it is.
	ReplyRedirect bool `json:"reply_redirect"`
}

// ConnectionStates are the connections of the latest version of agent, by name.
func (e *Engine) ConnectionStates(ctx context.Context, agent string) ([]ConnectionState, error) {
	return ConnectionStates(ctx, e.pool, agent)
}

// ConnectionStates is Engine.ConnectionStates in q.
func ConnectionStates(ctx context.Context, q Querier, agent string) ([]ConnectionState, error) {
	var latest uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL
		ORDER BY applied_at DESC LIMIT 1`, agent).Scan(&latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return []ConnectionState{}, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := packageOf(ctx, q, latest)
	if err != nil {
		return nil, err
	}
	out := []ConnectionState{}
	for _, name := range sortedNames(p.Connections) {
		cv, err := ConnectionVersion(ctx, q, agent, name)
		if err != nil {
			return nil, err
		}
		st := ConnectionState{Name: name, Declared: p.Connections[name].Status, Effective: cv.Mode, Pending: cv.Pending,
			ReplyRedirect: cv.Grant == nil || cv.Grant.ReplyRedirect}
		if st.Pending == nil {
			st.Pending = []string{}
		}
		if err := q.QueryRow(ctx, `SELECT version FROM agent_versions WHERE id = $1`, cv.VersionID).Scan(&st.Version); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// Grants are the grants of the connections of agent, by connection.
func Grants(ctx context.Context, q Querier, agent string) (map[string]*Grant, error) {
	rows, err := q.Query(ctx, `SELECT connection, version_id, mode, reply_redirect, surface, off_by_owner FROM connection_live WHERE agent = $1`, agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Grant{}
	for rows.Next() {
		var name string
		var id uuid.UUID
		var g Grant
		var surface []byte
		if err := rows.Scan(&name, &id, &g.Mode, &g.ReplyRedirect, &surface, &g.OffByOwner); err != nil {
			return nil, err
		}
		g.VersionID = id.String()
		if err := json.Unmarshal(surface, &g.Surface); err != nil {
			return nil, err
		}
		out[name] = &g
	}
	return out, rows.Err()
}

// PublishedStates are the connections of a package about to be published, under the grants there
// are now: how each would run and what of it would wait for a grant.
func PublishedStates(ctx context.Context, q Querier, agent string, stored []byte) ([]ConnectionState, error) {
	var p Package
	if err := json.Unmarshal(stored, &p); err != nil {
		return nil, fmt.Errorf("decode package: %w", err)
	}
	grants, err := Grants(ctx, q, agent)
	if err != nil {
		return nil, err
	}
	out := []ConnectionState{}
	for _, name := range sortedNames(p.Connections) {
		mode, pending := Effective(p, name, grants[name])
		if pending == nil {
			pending = []string{}
		}
		g := grants[name]
		out = append(out, ConnectionState{Name: name, Declared: p.Connections[name].Status, Effective: mode, Pending: pending,
			ReplyRedirect: g == nil || g.ReplyRedirect})
	}
	return out, nil
}

// The modes of a connection and an agent as the section "Agents" shows them (spec 012, FR-012).
const (
	ModeAwaitingGrant = "awaiting_grant"
	ModeLive          = "live"
	ModeShadow        = "shadow"
	ModeMixed         = "mixed"
)

// ConnectionMode is the mode of a connection: anything waiting for a grant (pending, the mode too) –
// awaiting_grant; else active – live; shadow or ungranted – shadow. A paused connection has none ("").
func ConnectionMode(c ConnectionState) string {
	if len(c.Pending) > 0 {
		return ModeAwaitingGrant
	}
	switch c.Effective {
	case EffActive:
		return ModeLive
	case EffShadow, EffUngranted:
		return ModeShadow
	}
	return ""
}

// AgentMode is the mode of an agent by its connections: any awaiting_grant – awaiting_grant; all live –
// live; all shadow – shadow; else mixed. No connection with a mode – "" (no label). Switches do not
// count: they are in the state.
func AgentMode(cs []ConnectionState) string {
	seen := map[string]bool{}
	for _, c := range cs {
		if m := ConnectionMode(c); m != "" {
			seen[m] = true
		}
	}
	switch {
	case seen[ModeAwaitingGrant]:
		return ModeAwaitingGrant
	case len(seen) == 0:
		return ""
	case len(seen) > 1:
		return ModeMixed
	case seen[ModeLive]:
		return ModeLive
	}
	return ModeShadow
}
