package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"
)

// state is the row of integrations_state.
type state struct {
	Source           *string
	Revision         string
	Generation       int64
	ValuesGeneration int64
}

func loadState(ctx context.Context, q querier, lock bool) (state, error) {
	sql := `SELECT source_id, revision, generation, values_generation FROM integrations_state`
	if lock {
		sql += ` FOR UPDATE`
	}
	var st state
	err := q.QueryRow(ctx, sql).Scan(&st.Source, &st.Revision, &st.Generation, &st.ValuesGeneration)
	return st, err
}

// LoadSnapshot reads the registry from the database.
func LoadSnapshot(ctx context.Context, q querier) (*Snapshot, error) {
	st, err := loadState(ctx, q, false)
	if err != nil {
		return nil, err
	}
	s := Snapshot{Generation: st.Generation, Revision: st.Revision, Servers: map[string]*Server{}, Secrets: map[string]*Secret{},
		Bindings: map[string]Binding{}}
	if st.Source != nil {
		s.Source = *st.Source
	}
	servers, err := loadServers(ctx, q)
	if err != nil {
		return nil, err
	}
	service, err := serviceAgents(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, srv := range servers {
		srv.service = service
		s.Servers[srv.Name] = srv
	}
	if s.Pools, err = loadPools(ctx, q, service); err != nil {
		return nil, err
	}
	if s.Endpoints, err = loadEndpoints(ctx, q, service); err != nil {
		return nil, err
	}
	if s.IntegrationAccesses, err = loadIntegrationAccesses(ctx, q); err != nil {
		return nil, err
	}
	systems, err := loadSystems(ctx, q, "")
	if err != nil {
		return nil, err
	}
	if err := attachListed(ctx, q, systems); err != nil {
		return nil, err
	}
	s.Systems = map[string]*System{}
	for _, y := range systems {
		s.Systems[y.Name] = y
	}
	added, err := loadOrgSystems(ctx, q, "")
	if err != nil {
		return nil, err
	}
	for _, y := range added {
		s.AddOrgSystem(y)
	}
	if s.SystemOrgs, err = loadSystemOrgs(ctx, q); err != nil {
		return nil, err
	}
	if s.SystemStops, err = loadSystemStops(ctx, q); err != nil {
		return nil, err
	}
	if err = s.loadSwitches(ctx, q); err != nil {
		return nil, err
	}
	if s.SystemConnections, err = loadSystemConnections(ctx, q); err != nil {
		return nil, err
	}
	if s.keyRefs, err = loadKeyRefs(ctx, q); err != nil {
		return nil, err
	}
	var owners []byte
	if err := q.QueryRow(ctx, `SELECT owners, links_for FROM integrations_state`).Scan(&owners, &s.LinksFor); err != nil {
		return nil, err
	}
	if owners != nil {
		if err := json.Unmarshal(owners, &s.Owners); err != nil {
			return nil, fmt.Errorf("integrations_state.owners: %w", err)
		}
	}
	if p := s.Pools[s.Owners.GeneratedPool]; p != nil {
		p.Generated = true
	}
	secrets, err := loadSecrets(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, sec := range secrets {
		s.Secrets[sec.Name] = sec
	}
	if s.Access, err = loadAccess(ctx, q); err != nil {
		return nil, err
	}
	bindings, err := loadBindings(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, b := range bindings {
		s.Bindings[b.Ref] = b
	}
	agents, err := PublishedAgents(ctx, q)
	if err != nil {
		return nil, err
	}
	s.Refs = namingSet(servers, s.Access, PackageRefs(agents))
	return NewSnapshot(s), nil
}

// namingSet is the set S: refs of read, of access and of the published packages.
func namingSet(servers []*Server, access []Access, pkgRefs []string) []string {
	out := slices.Clone(pkgRefs)
	add := func(r string) {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	for _, srv := range servers {
		for r := range srv.Read {
			add(r)
		}
	}
	for _, a := range access {
		add(a.Ref)
	}
	sort.Strings(out)
	return out
}

func loadServers(ctx context.Context, q querier) ([]*Server, error) {
	rows, err := q.Query(ctx, `
		SELECT name, owner, url, origin, gateway, refs, separator, auth, read, agents, call_timeout_ms, max_result_bytes, list_ttl_s
		FROM mcp_servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Server
	for rows.Next() {
		var s Server
		var auth, read []byte
		var agents []string
		var callMS, ttlS int64
		if err := rows.Scan(&s.Name, &s.Owner, &s.URL, &s.Origin, &s.Gateway, &s.Refs, &s.Separator, &auth, &read, &agents,
			&callMS, &s.MaxResultBytes, &ttlS); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(auth, &s.Auth); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(read, &s.Read); err != nil {
			return nil, err
		}
		if s.Read == nil {
			s.Read = map[string][]string{}
		}
		s.AnyAgent, s.Agents = agents == nil, agents
		s.CallTimeout, s.ListTTL = time.Duration(callMS)*time.Millisecond, time.Duration(ttlS)*time.Second
		out = append(out, &s)
	}
	return out, rows.Err()
}

func loadSecrets(ctx context.Context, q querier) ([]*Secret, error) {
	rows, err := q.Query(ctx, `SELECT name, owner, ref, ref_canonical, origin FROM integration_secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Secret
	for rows.Next() {
		var s Secret
		if err := rows.Scan(&s.Name, &s.Owner, &s.Ref, &s.RefCanonical, &s.Origin); err != nil {
			return nil, err
		}
		out = append(out, &s)
	}
	return out, rows.Err()
}

func loadAccess(ctx context.Context, q querier) ([]Access, error) {
	rows, err := q.Query(ctx, `
		SELECT agent, server, ref, function, via, approval, owner, granted_by, granted_at, in_shadow FROM tool_access
		WHERE org_id = charter_default_org() -- the file gives accesses to agents of the default organization
		ORDER BY agent, server, ref, function`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Access
	for rows.Next() {
		var a Access
		if err := rows.Scan(&a.Agent, &a.Server, &a.Ref, &a.Function, &a.Via, &a.Approval, &a.Owner, &a.GrantedBy, &a.GrantedAt, &a.InShadow); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func loadBindings(ctx context.Context, q querier) ([]Binding, error) {
	rows, err := q.Query(ctx, `SELECT ref, template, origin FROM secret_bindings ORDER BY ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		if err := rows.Scan(&b.Ref, &b.Template, &b.Origin); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// serviceAgents are the agents of the service account of the platform: "*" of the registry is them.
// A transfer and a new agent of the service account raise the generation, so a snapshot sees them.
func serviceAgents(ctx context.Context, q querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, `SELECT a.name FROM agents a JOIN accounts o ON o.id = a.owner_id
		WHERE o.issuer = 'charter' AND o.subject = 'platform' AND a.org_id = charter_default_org()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
