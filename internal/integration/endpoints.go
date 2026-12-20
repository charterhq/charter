package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/secret"
)

// FileEndpoint is an HTTP endpoint of the file: a system package scripts read through the core. The core
// puts the key; the script never sees it.
type FileEndpoint struct {
	Name     string   `yaml:"name"`
	URL      string   `yaml:"url"`
	Auth     FileAuth `yaml:"auth"`
	Prefixes []string `yaml:"prefixes"`
	Agents   Agents   `yaml:"agents"`
}

// Endpoint is an HTTP endpoint scripts of its agents read under its prefixes.
type Endpoint struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
	// Origin is the normalized origin of the url: the core sends requests only there.
	Origin   string   `json:"origin"`
	Auth     Auth     `json:"auth"`
	Prefixes []string `json:"prefixes"`
	AnyAgent bool     `json:"any_agent"`
	Agents   []string `json:"agents"`

	service map[string]bool
}

// EndpointReport is an endpoint of the file as apply reports it.
type EndpointReport struct {
	Name     string   `json:"name"`
	Origin   string   `json:"origin"`
	Prefixes []string `json:"prefixes"`
	Secret   string   `json:"secret"`
	Agents   []string `json:"agents"`
}

// Admits says whether scripts of the agent may read the endpoint: by its name, or by "*" an agent of the
// service account (rule of 016).
func (e *Endpoint) Admits(k access.AgentKey) bool {
	if !k.Default() {
		return false
	}
	if slices.Contains(e.Agents, k.Name) {
		return true
	}
	return e.AnyAgent && (e.service == nil || e.service[k.Name])
}

// server is the endpoint as a server with a header key: the keys are read the way they are for servers.
func (e *Endpoint) server() *Server {
	return &Server{Name: e.Name, Origin: e.Origin, Auth: e.Auth}
}

// EndpointKey reads the header the core puts on a request to the endpoint.
func (s *Snapshot) EndpointKey(ctx context.Context, store *secret.Store, e *Endpoint) (Key, error) {
	return s.KeyOf(ctx, store, e.server(), "")
}

// EndpointKeyRefs are the references of the key of an endpoint: a refused key reads them again.
func (s *Snapshot) EndpointKeyRefs(e *Endpoint) []secret.Ref { return s.KeyRefs(e.server(), "") }

// validateEndpoints checks the endpoints of the file and adds them to the desired registry.
func validateEndpoints(f *File, d *Desired, secrets map[string]*Secret, add func(string, string, ...any)) {
	seen := map[string]bool{}
	for i, fe := range f.Endpoints {
		p := fmt.Sprintf("http_endpoints[%d]", i)
		if !nameRe.MatchString(fe.Name) {
			add(p+".name", "lower-case letters, digits and dashes")
		} else if seen[fe.Name] {
			add(p+".name", "endpoint %s is named twice", fe.Name)
		}
		seen[fe.Name] = true
		e := &Endpoint{Name: fe.Name, Owner: OwnerFile}
		if o, err := OriginOnly(fe.URL); err != nil {
			add(p+".url", "%v", err)
		} else {
			e.Origin = o
		}
		// a script reads with one key of the installation: a key per agent is a later step
		if fe.Auth.Type != AuthHeader {
			add(p+".auth.type", "header: the core puts one key of the installation")
		} else {
			checkAuth(p+".auth", fe.Auth, secrets, d.refs, e.Origin, add)
		}
		e.Auth = Auth{Type: fe.Auth.Type, Header: fe.Auth.Header, Scheme: fe.Auth.Scheme, Secret: fe.Auth.Secret}
		if len(fe.Prefixes) == 0 {
			add(p+".prefixes", "name at least one path prefix scripts may read under")
		}
		for j, pre := range fe.Prefixes {
			if problem := prefixProblem(pre); problem != "" {
				add(fmt.Sprintf("%s.prefixes[%d]", p, j), "%s", problem)
			}
		}
		e.Prefixes = append([]string{}, fe.Prefixes...)
		if fe.Agents.Set && !fe.Agents.Any {
			e.Agents = append([]string{}, fe.Agents.List...)
		} else {
			e.AnyAgent = true
		}
		d.Endpoints = append(d.Endpoints, e)
	}
}

// prefixProblem says what is wrong with a path prefix: it is an absolute path without a query,
// escapes, dot segments or empty segments, the way the proxy compares paths.
func prefixProblem(pre string) string {
	switch {
	case !strings.HasPrefix(pre, "/"):
		return fmt.Sprintf("%q: a prefix starts with /", pre)
	case strings.ContainsAny(pre, "?#%\\"):
		return fmt.Sprintf("%q: a prefix is a plain path, without ?, #, %% or \\", pre)
	case strings.ContainsFunc(pre, func(r rune) bool { return r < 0x21 || r == 0x7f }):
		return fmt.Sprintf("%q: a prefix has no spaces or control characters", pre)
	}
	segs := strings.Split(strings.TrimSuffix(strings.TrimPrefix(pre, "/"), "/"), "/")
	for _, s := range segs {
		if (s == "" && pre != "/") || s == "." || s == ".." {
			return fmt.Sprintf("%q: a prefix has no empty, . or .. segments", pre)
		}
	}
	return ""
}

// endpointWarnings are what an apply says of endpoints without stopping it.
func endpointWarnings(d *Desired) []string {
	var out []string
	for _, e := range d.Endpoints {
		if slices.Contains(e.Prefixes, "/") {
			out = append(out, fmt.Sprintf("http_endpoints %s: prefix / lets scripts read everything the key reads", e.Name))
		}
	}
	return out
}

// EndpointsOf are the endpoints scripts of the agent may read, by name.
func (s *Snapshot) EndpointsOf(agent access.AgentKey) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, e := range s.Endpoints {
		if e.Admits(agent) {
			out = append(out, e.Name)
		}
	}
	slices.Sort(out)
	return out
}

func loadEndpoints(ctx context.Context, q querier, service map[string]bool) (map[string]*Endpoint, error) {
	rows, err := q.Query(ctx, `SELECT name, owner, url, auth, prefixes, agents FROM http_endpoints ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Endpoint{}
	for rows.Next() {
		var e Endpoint
		var auth []byte
		var agents []string
		if err := rows.Scan(&e.Name, &e.Owner, &e.Origin, &auth, &e.Prefixes, &agents); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(auth, &e.Auth); err != nil {
			return nil, fmt.Errorf("endpoint %s: auth: %w", e.Name, err)
		}
		if agents == nil {
			e.AnyAgent = true
		} else {
			e.Agents = agents
		}
		e.service = service
		out[e.Name] = &e
	}
	return out, rows.Err()
}
