// Package integration keeps the registry of integrations: MCP servers, the secrets their requests carry
// and the access of agents to functions with side effects. It reads and checks the integrations file,
// applies it all or nothing, keeps a snapshot of the registry in every replica and checks the servers.
package integration

import (
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/secret"
)

// Owners of registry objects: the integrations file now, the UI later.
const (
	OwnerFile = "file"
	OwnerUI   = "ui"
)

// Paths and approvals of an access.
const (
	ViaAction        = "action"
	ViaLoop          = "loop"
	ApprovalRequired = "required"
	ApprovalAny      = "any"
)

// Kinds of server auth.
const (
	AuthNone        = "none"
	AuthHeader      = "header"
	AuthAgentHeader = "agent_header"
)

// Defaults and limits of a server.
const (
	DefaultCallTimeout    = 2 * time.Minute
	DefaultMaxResultBytes = 64 << 10
	DefaultListTTL        = 5 * time.Minute
	MinResultBytes        = 1024
	MaxResultBytes        = 16 << 20
	MinListTTL            = 10 * time.Second
	MaxListTTL            = time.Hour
	MinCallTimeout        = time.Second
)

// Auth says what header a request to a server carries.
type Auth struct {
	Type     string `json:"type"`
	Header   string `json:"header,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

// HeaderName is the header of the key, Authorization by default.
func (a Auth) HeaderName() string {
	if a.Header == "" {
		return "Authorization"
	}
	return a.Header
}

// Server is an MCP server of the registry.
// SkillSource is a git repository the core reads skills from when a package names them by tag.
type SkillSource struct {
	Name     string    `json:"name"`
	Owner    string    `json:"owner"`
	URL      string    `json:"url"`
	Origin   string    `json:"origin"`
	Auth     SkillAuth `json:"auth"`
	AnyAgent bool      `json:"any_agent"`
	Agents   []string  `json:"agents"`
}

// SkillAuth is how the core reads a skill source: none, or basic with a user name and a secret.
type SkillAuth struct {
	Type     string `json:"type"`
	Username string `json:"username,omitempty"`
	Secret   string `json:"secret,omitempty"`
}

// Allows says whether the agent may read the skill source.
func (s *SkillSource) Allows(agent string) bool {
	if s.AnyAgent {
		return true
	}
	for _, a := range s.Agents {
		if a == agent {
			return true
		}
	}
	return false
}

type Server struct {
	Name   string `json:"name"`
	Owner  string `json:"owner"`
	URL    string `json:"url"`
	Origin string `json:"origin"`
	// Gateway serves every ref ("refs: *"); otherwise Refs are the refs it serves.
	Gateway   bool     `json:"gateway"`
	Refs      []string `json:"refs"`
	Separator string   `json:"separator"`
	Auth      Auth     `json:"auth"`
	// Read are the functions to read by ref: every agent the server lets in sees them.
	Read map[string][]string `json:"read"`
	// AnyAgent lets every agent in; otherwise only Agents (empty: nobody).
	AnyAgent       bool          `json:"any_agent"`
	Agents         []string      `json:"agents"`
	CallTimeout    time.Duration `json:"call_timeout"`
	MaxResultBytes int           `json:"max_result_bytes"`
	ListTTL        time.Duration `json:"list_ttl"`

	// service are the agents of the service account of the platform, in a snapshot of the registry:
	// "*" lets in only them, an agent of an owner gets a server by its name only. nil outside a
	// snapshot (a file being checked): "*" is every agent there.
	service map[string]bool
}

// Admits says whether the agent may use the server at all: by its name, or by "*" an agent of the
// service account; the names of the file are of the default organization (spec 022).
func (s *Server) Admits(k access.AgentKey) bool {
	if !k.Default() {
		return false
	}
	if slices.Contains(s.Agents, k.Name) {
		return true
	}
	return s.AnyAgent && (s.service == nil || s.service[k.Name])
}

// Prefixed says whether functions of the server are named "<ref><separator><function>": a gateway and a
// direct server of several refs name them so, a direct server of one ref names them as they are.
func (s *Server) Prefixed() bool { return s.Gateway || len(s.Refs) > 1 }

// ServerName is the name of a function of the package on the server.
func (s *Server) ServerName(ref, function string) string {
	if s.Prefixed() {
		return ref + s.Separator + function
	}
	return function
}

// IsRead says whether the function of the ref is to read.
func (s *Server) IsRead(ref, function string) bool { return slices.Contains(s.Read[ref], function) }

// Secret is a secret of the registry: a reference to a value and the origin it may go to. The value
// lives in its backend, never here.
type Secret struct {
	Name         string `json:"name"`
	Owner        string `json:"owner"`
	Ref          string `json:"ref"`
	RefCanonical string `json:"ref_canonical"`
	Origin       string `json:"origin"`
}

// Access lets an agent call a function with side effects of a ref through a server.
type Access struct {
	Agent    string `json:"agent"`
	Server   string `json:"server"`
	Ref      string `json:"ref"`
	Function string `json:"function"`
	Via      string `json:"via"`
	Approval string `json:"approval"`
	// InShadow lets the action of a scenario run while its connection is in shadow: the platform says so
	// for a function whose arguments keep it to a sandbox. Only with via: action and approval: any.
	InShadow  bool      `json:"in_shadow,omitempty"`
	Owner     string    `json:"owner"`
	GrantedBy string    `json:"granted_by,omitempty"`
	GrantedAt time.Time `json:"granted_at,omitzero"`
}

// Binding ties the canonical form of a secret reference to the origin its value may go to.
type Binding struct {
	Ref      string `json:"ref"`
	Template bool   `json:"template"`
	Origin   string `json:"origin"`
}

// Snapshot is the registry as a replica sees it. It never changes: a new generation is a new snapshot.
type Snapshot struct {
	Generation int64
	Revision   string
	Source     string
	Servers    map[string]*Server
	Secrets    map[string]*Secret
	Access     []Access
	Bindings   map[string]Binding
	// Pools are the pools of script runners.
	Pools map[string]*Pool
	// Endpoints are the HTTP endpoints scripts read through the core.
	Endpoints map[string]*Endpoint
	// Owners is what owners of agents may do with integrations; Enabled false without the section.
	Owners Owners
	// IntegrationAccesses are the accesses owners of agents entered, by agent and integration.
	IntegrationAccesses map[string]*IntegrationAccess
	// Systems are the systems of the file; SystemOrgs the addresses of organizations, to tell which one is open
	// to whom; SystemConnections what owners connected, by agent and system.
	Systems           map[string]*System
	SystemOrgs        map[uuid.UUID]string
	SystemConnections map[string]*SystemConnection
	// OrgSystems are the systems administrators added, each for its organization (Named).
	OrgSystems map[orgSystem]*System
	// SystemStops are the systems people stopped, by name.
	SystemStops map[string][]Stop
	// SystemClosed, SystemChoices and SystemKnown are the switches of functions (SwitchesOf).
	SystemClosed  map[orgSystem]map[string]bool
	SystemChoices map[ownerSystem]map[string]Choice
	SystemKnown   map[string]map[string]bool
	// LinksFor are the agents the file lets read links; nil – the builder alone.
	LinksFor []string
	// keyRefs are the references of the keys people have: the masker knows the values and nobody reads a key by the
	// snapshot.
	keyRefs []secret.Ref
	// Refs is the set S of the naming rule: refs of read, of access and of the latest published
	// packages; the name of a function on a prefixed server is parsed by the longest of them.
	Refs []string

	direct  map[string]*Server
	gateway *Server
	access  map[accessKey]Access
}

type accessKey struct{ agent, ref, function string }

// Empty says the registry has no servers, no systems, no pools of script runners and lets nobody have systems of
// their own: the tools port is off.
func (s *Snapshot) Empty() bool {
	return s == nil || (len(s.Servers) == 0 && len(s.Pools) == 0 && len(s.Systems) == 0 && len(s.OrgSystems) == 0 && !s.Owners.Enabled)
}

// index builds the lookups of a snapshot.
func (s *Snapshot) index() *Snapshot {
	s.direct, s.gateway, s.access = map[string]*Server{}, nil, map[accessKey]Access{}
	for _, srv := range s.Servers {
		if srv.Gateway {
			s.gateway = srv
			continue
		}
		for _, ref := range srv.Refs {
			s.direct[ref] = srv
		}
	}
	for _, a := range s.Access {
		s.access[accessKey{a.Agent, a.Ref, a.Function}] = a
	}
	return s
}

// Resolve finds the server of a ref: a direct server that names it, else the gateway, else none.
func (s *Snapshot) Resolve(ref string) (*Server, bool) {
	if s == nil || ref == ScriptRef {
		return nil, false
	}
	if srv, ok := s.direct[ref]; ok {
		return srv, true
	}
	if s.gateway != nil {
		return s.gateway, true
	}
	return nil, false
}

// Grant returns the access of an agent to a function of a ref, if any: the file gives accesses to
// agents of the default organization.
func (s *Snapshot) Grant(k access.AgentKey, ref, function string) (Access, bool) {
	if s == nil || !k.Default() {
		return Access{}, false
	}
	a, ok := s.access[accessKey{k.Name, ref, function}]
	return a, ok
}

// SecretOf returns a secret by name.
func (s *Snapshot) SecretOf(name string) (*Secret, bool) {
	if s == nil || name == "" {
		return nil, false
	}
	sec, ok := s.Secrets[name]
	return sec, ok
}

// SplitTool splits a package name "ref.function" (the function may hold dots).
func SplitTool(tool string) (ref, function string) {
	ref, function, _ = strings.Cut(tool, ".")
	return ref, function
}

// NewSnapshot builds a snapshot with its lookups; tests and the loader use it.
func NewSnapshot(s Snapshot) *Snapshot {
	if s.Servers == nil {
		s.Servers = map[string]*Server{}
	}
	if s.Secrets == nil {
		s.Secrets = map[string]*Secret{}
	}
	if s.Bindings == nil {
		s.Bindings = map[string]Binding{}
	}
	if s.Pools == nil {
		s.Pools = map[string]*Pool{}
	}
	if s.Endpoints == nil {
		s.Endpoints = map[string]*Endpoint{}
	}
	return s.index()
}

// Owners lets owners of agents enter accesses to integrations of their packages (spec 019): which
// hosts, which private networks and ports, and the pool of runners for code a model wrote.
type Owners struct {
	Enabled         bool     `json:"enabled"`
	HostsAllow      []string `json:"hosts_allow,omitempty"`
	HostsDeny       []string `json:"hosts_deny,omitempty"`
	PrivateNetworks []string `json:"private_networks,omitempty"`
	Ports           []int    `json:"ports,omitempty"`
	AllowHTTP       bool     `json:"allow_http,omitempty"`
	GeneratedPool   string   `json:"generated_pool,omitempty"`
	// Changes: agents may change systems their packages describe themselves, each time by the word of the owner.
	Changes bool `json:"changes,omitempty"`
}

// HostAllowed says whether owners may enter an access to the host: deny wins over allow, an empty
// allow lets every host. A rule is a domain suffix: example.com names example.com and its subdomains.
func (o Owners) HostAllowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	under := func(rule string) bool { return host == rule || strings.HasSuffix(host, "."+rule) }
	for _, r := range o.HostsDeny {
		if under(r) {
			return false
		}
	}
	if len(o.HostsAllow) == 0 {
		return true
	}
	for _, r := range o.HostsAllow {
		if under(r) {
			return true
		}
	}
	return false
}
