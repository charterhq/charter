package run

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// packagesOf is packageOf for many versions: the ones not decoded yet come in one query and fill the
// cache. A package that does not decode is in bad, not in the answer.
func packagesOf(ctx context.Context, q Querier, ids []uuid.UUID) (map[uuid.UUID]Package, map[uuid.UUID]error, error) {
	out := map[uuid.UUID]Package{}
	var missing []uuid.UUID
	packages.Lock()
	for _, id := range ids {
		if p, ok := packages.m[id]; ok {
			out[id] = p
		} else {
			missing = append(missing, id)
		}
	}
	packages.Unlock()
	if len(missing) == 0 {
		return out, nil, nil
	}
	rows, err := q.Query(ctx, `SELECT id, package FROM agent_versions WHERE id = ANY($1)`, missing)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	bad := map[uuid.UUID]error{}
	for rows.Next() {
		var id uuid.UUID
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, nil, err
		}
		var p Package
		if err := json.Unmarshal(raw, &p); err != nil {
			bad[id] = fmt.Errorf("decode package: %w", err)
			continue
		}
		out[id] = p
		packages.Lock()
		if len(packages.m) >= packagesKept {
			packages.m = map[uuid.UUID]Package{}
		}
		packages.m[id] = p
		packages.Unlock()
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, id := range missing {
		if _, ok := out[id]; !ok && bad[id] == nil {
			bad[id] = pgx.ErrNoRows
		}
	}
	return out, bad, nil
}

// latestVersion is the latest version of an agent.
type latestVersion struct {
	agent   string
	id      uuid.UUID
	version string
}

// latestVersions are the latest versions of the agents named (nil: of every agent), in one query.
func latestVersions(ctx context.Context, q Querier, agents []string) ([]latestVersion, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (agent) agent, id, version FROM agent_versions
		WHERE applied_at IS NOT NULL AND ($1::text[] IS NULL OR agent = ANY($1))
		ORDER BY agent, applied_at DESC`, agents)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (latestVersion, error) {
		var l latestVersion
		return l, r.Scan(&l.agent, &l.id, &l.version)
	})
}

// grantsOf are the grants of the connections of the agents named (nil: of every agent), by agent and
// connection, in one query.
func grantsOf(ctx context.Context, q Querier, agents []string) (map[string]map[string]*Grant, error) {
	rows, err := q.Query(ctx, `
		SELECT agent, connection, version_id, mode, reply_redirect, surface, off_by_owner FROM connection_live
		WHERE $1::text[] IS NULL OR agent = ANY($1)`, agents)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]*Grant{}
	for rows.Next() {
		var agent, name string
		var id uuid.UUID
		var g Grant
		var surface []byte
		if err := rows.Scan(&agent, &name, &id, &g.Mode, &g.ReplyRedirect, &surface, &g.OffByOwner); err != nil {
			return nil, err
		}
		g.VersionID = id.String()
		if err := json.Unmarshal(surface, &g.Surface); err != nil {
			return nil, fmt.Errorf("surface of %s/%s: %w", agent, name, err)
		}
		if out[agent] == nil {
			out[agent] = map[string]*Grant{}
		}
		out[agent][name] = &g
	}
	return out, rows.Err()
}

// batchConn is a connection of the latest version of an agent and the version it runs on.
type batchConn struct {
	connVersion
	version  string // the number of the version it runs on
	declared string // the status the latest version declares, whichever version runs
}

// connectionVersionsOf is ConnectionVersion for every connection of the latest version of the agents
// named (nil: every agent) in a constant number of queries: the latest versions, the grants and the
// packages not cached yet. A connection whose latest version goes past the surface of its grant takes
// ConnectionVersion (up to versionsBack versions): bounded, and rare – it waits for the platform.
// A package that does not decode is reported to warn and its agent left out.
func connectionVersionsOf(ctx context.Context, q Querier, agents []string, warn func(string, ...any)) (map[string][]batchConn, error) {
	latest, err := latestVersions(ctx, q, agents)
	if err != nil {
		return nil, err
	}
	grants, err := grantsOf(ctx, q, agents)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(latest))
	for i, l := range latest {
		ids[i] = l.id
	}
	pkgs, bad, err := packagesOf(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]batchConn{}
	for _, l := range latest {
		p, ok := pkgs[l.id]
		if !ok {
			warn("bad package", "agent", l.agent, "err", bad[l.id])
			continue
		}
		conns := []batchConn{}
		for _, name := range sortedNames(p.Connections) {
			g := grants[l.agent][name]
			mode, pending := Effective(p, name, g)
			bc := batchConn{connVersion: connVersion{agent: l.agent, connection: name,
				cv: ConnVersion{VersionID: l.id, Package: p, Mode: mode, Pending: pending, Latest: true, Grant: g}},
				version: l.version, declared: p.Connections[name].Status}
			if g != nil && surfacePending(pending) {
				cv, err := ConnectionVersion(ctx, q, l.agent, name)
				if err != nil {
					warn("version of a connection", "agent", l.agent, "connection", name, "err", err)
					continue
				}
				bc.cv = cv
				if err := q.QueryRow(ctx, `SELECT version FROM agent_versions WHERE id = $1`, cv.VersionID).Scan(&bc.version); err != nil {
					return nil, err
				}
			}
			conns = append(conns, bc)
		}
		out[l.agent] = conns
	}
	return out, nil
}

// ConnectionStatesFor is ConnectionStates for many agents in a constant number of queries (a
// connection waiting past its surface costs a few more). An agent without a version has none.
func ConnectionStatesFor(ctx context.Context, q Querier, agents []string) (map[string][]ConnectionState, error) {
	if agents == nil {
		agents = []string{}
	}
	var failed error
	conns, err := connectionVersionsOf(ctx, q, agents, func(msg string, args ...any) {
		if failed == nil {
			failed = fmt.Errorf("%s: %v", msg, args)
		}
	})
	if err != nil {
		return nil, err
	}
	if failed != nil {
		return nil, failed
	}
	out := make(map[string][]ConnectionState, len(agents))
	for _, a := range agents {
		states := []ConnectionState{}
		for _, c := range conns[a] {
			st := ConnectionState{Name: c.connection, Declared: c.declared, Effective: c.cv.Mode, Pending: c.cv.Pending, Version: c.version,
				ReplyRedirect: c.cv.Grant == nil || c.cv.Grant.ReplyRedirect}
			if st.Pending == nil {
				st.Pending = []string{}
			}
			states = append(states, st)
		}
		out[a] = states
	}
	return out, nil
}

// LatestPackages are the packages of the latest versions of the agents named, by agent, in a constant
// number of queries (the decoded ones come from the cache). An agent without a version is not there.
// For reading only: what runs is ConnectionVersion's to say.
func LatestPackages(ctx context.Context, q Querier, agents []string) (map[string]Package, error) {
	if agents == nil {
		agents = []string{}
	}
	latest, err := latestVersions(ctx, q, agents)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(latest))
	for i, l := range latest {
		ids[i] = l.id
	}
	pkgs, bad, err := packagesOf(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Package, len(latest))
	for _, l := range latest {
		if p, ok := pkgs[l.id]; ok {
			out[l.agent] = p
		} else {
			return nil, fmt.Errorf("package of %s: %w", l.agent, bad[l.id])
		}
	}
	return out, nil
}
