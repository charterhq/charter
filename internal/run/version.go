package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Querier is a pool, a connection or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ConnVersion is the version a connection of an agent runs on now and how: the one answer every way
// a run starts takes its version and its mode from.
type ConnVersion struct {
	VersionID uuid.UUID
	Package   Package
	// Mode is EffActive, EffShadow, EffUngranted or EffPaused (paused also for a package without the
	// connection).
	Mode string
	// Pending are the fields of the latest version that wait for a grant; Latest is false when the
	// connection runs on an earlier version because the latest went past its surface.
	Pending []string
	Latest  bool
	Grant   *Grant
}

// Shadow says a run of it does not act and answers in the shadow channel at most.
func (v ConnVersion) Shadow() bool { return v.Mode == EffShadow || v.Mode == EffUngranted }

// versionsBack is how many versions after the granted one ConnectionVersion looks through for the
// newest one within the surface.
const versionsBack = 20

// ConnectionVersion is the version of agent a connection runs on and its mode, by the grant of the
// connection and its surface. Without a grant: the latest version in shadow, the journal only. With
// one: the latest version when it is within the surface, else the newest version within it since the
// granted one (the grant moves with the versions within it), else the granted one; the latest then
// waits (Pending). Every way a run starts asks it: Accept, a transition, an action over an object, a
// schedule, Route, CallSource, Listeners, MayTalk, Say and the spec of an object. A package from
// before connections were stored runs as it says.
func ConnectionVersion(ctx context.Context, q Querier, agent, connection string) (ConnVersion, error) {
	var latest uuid.UUID
	var grantVersion *uuid.UUID
	var mode *string
	var redirect *bool
	var surface []byte
	err := q.QueryRow(ctx, `
		SELECT v.id, g.version_id, g.mode, g.reply_redirect, g.surface
		FROM agent_versions v LEFT JOIN connection_live g ON g.agent = v.agent AND g.connection = $2
		WHERE v.agent = $1 AND v.applied_at IS NOT NULL
		ORDER BY v.applied_at DESC LIMIT 1`, agent, connection).Scan(&latest, &grantVersion, &mode, &redirect, &surface)
	if errors.Is(err, pgx.ErrNoRows) {
		return ConnVersion{}, fmt.Errorf("%s: %w", agent, ErrNoVersion)
	}
	if err != nil {
		return ConnVersion{}, err
	}
	pkg, err := packageOf(ctx, q, latest)
	if err != nil {
		return ConnVersion{}, err
	}
	out := ConnVersion{VersionID: latest, Package: pkg, Latest: true}
	if len(pkg.Connections) == 0 {
		out.Mode = EffActive // a package from before connections: launches name any connection
		return out, nil
	}
	if _, ok := pkg.Connections[connection]; !ok {
		out.Mode = EffPaused
		return out, nil
	}
	if grantVersion != nil {
		out.Grant = &Grant{VersionID: grantVersion.String(), Mode: *mode, ReplyRedirect: *redirect}
		if err := json.Unmarshal(surface, &out.Grant.Surface); err != nil {
			return ConnVersion{}, fmt.Errorf("surface of %s/%s: %w", agent, connection, err)
		}
	}
	out.Mode, out.Pending = Effective(pkg, connection, out.Grant)
	if out.Grant == nil || !surfacePending(out.Pending) {
		return out, nil
	}
	// the latest goes past the surface: the newest version within it since the granted one runs
	rows, err := q.Query(ctx, `
		SELECT id FROM agent_versions
		WHERE agent = $1 AND applied_at IS NOT NULL AND id <> $3
		  AND applied_at >= (SELECT applied_at FROM agent_versions WHERE id = $2)
		ORDER BY applied_at DESC LIMIT $4`, agent, *grantVersion, latest, versionsBack)
	if err != nil {
		return ConnVersion{}, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return ConnVersion{}, err
	}
	pending := out.Pending
	for _, id := range ids {
		p, err := packageOf(ctx, q, id)
		if err != nil {
			return ConnVersion{}, err
		}
		if len(Outside(SurfaceOf(p, connection), out.Grant.Surface)) > 0 {
			continue
		}
		mode, _ := Effective(p, connection, out.Grant)
		return ConnVersion{VersionID: id, Package: p, Mode: mode, Pending: pending, Grant: out.Grant}, nil
	}
	// nothing within since the grant: the granted version itself (a grant always fits its own version)
	p, err := packageOf(ctx, q, *grantVersion)
	if err != nil {
		return ConnVersion{}, err
	}
	mode2, _ := Effective(p, connection, out.Grant)
	return ConnVersion{VersionID: *grantVersion, Package: p, Mode: mode2, Pending: pending, Grant: out.Grant}, nil
}

// surfacePending says the pending fields go past the surface, not only the mode.
func surfacePending(pending []string) bool {
	for _, f := range pending {
		if f != "mode" {
			return true
		}
	}
	return false
}

// packages keeps decoded packages by version: a version never changes, so a decoded one is good for
// as long as the process runs. Bounded: past the bound it starts over.
var packages = struct {
	sync.Mutex
	m map[uuid.UUID]Package
}{m: map[uuid.UUID]Package{}}

const packagesKept = 256

func packageOf(ctx context.Context, q Querier, id uuid.UUID) (Package, error) {
	packages.Lock()
	p, ok := packages.m[id]
	packages.Unlock()
	if ok {
		return p, nil
	}
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT package FROM agent_versions WHERE id = $1`, id).Scan(&raw); err != nil {
		return Package{}, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return Package{}, fmt.Errorf("decode package: %w", err)
	}
	packages.Lock()
	if len(packages.m) >= packagesKept {
		packages.m = map[uuid.UUID]Package{}
	}
	packages.m[id] = p
	packages.Unlock()
	return p, nil
}

// connVersion is a connection of an agent and the version it runs on.
type connVersion struct {
	agent, connection string
	cv                ConnVersion
}

// only is the package of the version with this connection alone: what the connection runs.
func (c connVersion) only() Package {
	p := c.cv.Package
	p.Connections = map[string]Connection{}
	if conn, ok := c.cv.Package.Connections[c.connection]; ok {
		p.Connections[c.connection] = conn
	}
	return p
}

// connectionVersions are the connections of the latest version of every agent, each with the version
// it runs on. A package that does not decode is left out with a warning.
func connectionVersions(ctx context.Context, q Querier, warn func(string, ...any)) ([]connVersion, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (agent) agent, id FROM agent_versions WHERE applied_at IS NOT NULL
		ORDER BY agent, applied_at DESC`)
	if err != nil {
		return nil, err
	}
	type latest struct {
		agent string
		id    uuid.UUID
	}
	var all []latest
	for rows.Next() {
		var l latest
		if err := rows.Scan(&l.agent, &l.id); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []connVersion
	for _, l := range all {
		p, err := packageOf(ctx, q, l.id)
		if err != nil {
			warn("bad package", "agent", l.agent, "err", err)
			continue
		}
		for _, name := range sortedNames(p.Connections) {
			cv, err := ConnectionVersion(ctx, q, l.agent, name)
			if err != nil {
				warn("version of a connection", "agent", l.agent, "connection", name, "err", err)
				continue
			}
			out = append(out, connVersion{agent: l.agent, connection: name, cv: cv})
		}
	}
	return out, nil
}
