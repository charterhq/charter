package run

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
)

// CurrentPackage is the current version of an agent with its files: what a change in the settings of the
// agent is made on (spec 026).
type CurrentPackage struct {
	ID      uuid.UUID
	Version string
	Package Package
	Stored  json.RawMessage
	Files   []PublishFile
	// Taken are the numbers of the versions of the agent.
	Taken []string
	// Editable says why no version can be made of it here: source_git or no_files; nil – one can.
	Editable *PublishError
}

// CurrentOf reads the current version of an agent of the organization of the work.
func CurrentOf(ctx context.Context, q Querier, agent string) (CurrentPackage, error) {
	c, err := currentOf(ctx, q, agent)
	if err != nil {
		return CurrentPackage{}, err
	}
	out := CurrentPackage{ID: c.ID, Version: c.Version}
	if err := c.editable(agent); err != nil {
		errors.As(err, &out.Editable)
	}
	if out.Package, err = packageOf(ctx, q, c.ID); err != nil {
		return out, err
	}
	if err := q.QueryRow(ctx, `SELECT package FROM agent_versions WHERE id = $1`, c.ID).Scan(&out.Stored); err != nil {
		return out, err
	}
	if out.Files, err = versionFiles(ctx, q, c.ID); err != nil {
		return out, err
	}
	out.Taken, err = takenVersions(ctx, q, agent)
	return out, err
}

func takenVersions(ctx context.Context, q Querier, agent string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT version FROM agent_versions WHERE agent = $1 AND org_id = charter_org()`, agent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ScenariosOf are the scenarios a connection runs: the enabled ones, the transitions of the object and the
// actions over it (SurfaceOf).
func (p Package) ScenariosOf(connection string) []string {
	c := p.Connections[connection]
	var out []string
	for _, name := range sortedNames(p.Scenarios) {
		if s := p.Scenarios[name]; c.enables(name) || s.Transition != nil || s.ObjectAction() {
			out = append(out, name)
		}
	}
	return out
}

// PlaceConfirmed says whether the owner of the agent proved a channel by its code.
func PlaceConfirmed(ctx context.Context, q Querier, agent, channel string) (bool, error) {
	t, err := confirmedPlace(ctx, q, Holder{Agent: agent}, channel)
	return t != nil, err
}

// GrantLiveTx grants one connection live on a version, on its whole surface: its owner turned it on, or
// an administrator did for them. What the owner may not give is checked by the caller. A launch does not
// get to send the answer elsewhere, unless the grant that was there lets it.
func GrantLiveTx(ctx context.Context, tx pgx.Tx, agent, connection string, versionID uuid.UUID, p Package, by audit.Actor) error {
	return writeGrant(ctx, tx, agent, connection, newGrant{version: versionID, mode: GrantLive, surface: SurfaceOf(p, connection)}, by)
}

// GrantPlaceTx lets a connection write to the shadow channel of a version, its mode as it was. A
// connection without a grant has nothing to change; one whose version waits for something else keeps
// its grant, and the channel comes with that version.
func GrantPlaceTx(ctx context.Context, tx pgx.Tx, agent, connection string, versionID uuid.UUID, p Package, by audit.Actor) error {
	grants, err := Grants(ctx, tx, agent)
	if err != nil {
		return err
	}
	g := grants[connection]
	if g == nil || !WithinButPlace(SurfaceOf(p, connection), g.Surface) {
		return nil
	}
	s := g.Surface
	s.ShadowChannel = p.Connections[connection].Channels["shadow"]
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE connection_live SET version_id = $3, surface = $4
		WHERE agent = $1 AND connection = $2 AND org_id = charter_org()`, agent, connection, versionID, raw); err != nil {
		return err
	}
	return audit.Write(ctx, tx, by.Entry(audit.ConnectionLive, agent,
		map[string]any{"connection": connection, "version_id": versionID, "mode": g.Mode, "shadow_channel": true}))
}

// WithinButPlace says whether a surface is within the granted one but for its shadow channel.
func WithinButPlace(cur, granted Surface) bool {
	for _, f := range Outside(cur, granted) {
		if f != "shadow_channel" {
			return false
		}
	}
	return true
}

// AgentSettings is how an agent of the caller runs, for its settings.
type AgentSettings struct {
	CurrentPackage
	States []ConnectionState
	Grants map[string]*Grant
	// Places says of each connection with a shadow channel whether the agent writes there: by its grant, or
	// by a code of its owner without one.
	Places map[string]bool
	LiveBy string
}

// SettingsOf reads what the settings of an agent show. That the caller may see it is checked before.
func (e *Engine) SettingsOf(ctx context.Context, agent string) (AgentSettings, error) {
	out := AgentSettings{Places: map[string]bool{}}
	tx, err := e.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if out.CurrentPackage, err = CurrentOf(ctx, tx, agent); err != nil {
		return out, err
	}
	if out.States, err = ConnectionStates(ctx, tx, agent); err != nil {
		return out, err
	}
	if out.Grants, err = Grants(ctx, tx, agent); err != nil {
		return out, err
	}
	for name, c := range out.Package.Connections {
		ch := c.Channels["shadow"]
		if ch == "" {
			continue
		}
		if g := out.Grants[name]; g != nil {
			out.Places[name] = g.Surface.ShadowChannel == ch
		} else if out.Places[name], err = PlaceConfirmed(ctx, tx, agent, ch); err != nil {
			return out, err
		}
	}
	return out, tx.QueryRow(ctx, `SELECT live_by FROM organizations WHERE id = charter_org()`).Scan(&out.LiveBy)
}
