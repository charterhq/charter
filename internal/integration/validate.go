package integration

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/secret"
)

// Desired is the registry a file describes, after the static check: what apply writes.
type Desired struct {
	Source       string
	Servers      []*Server
	Secrets      []*Secret
	Access       []Access
	SkillSources []*SkillSource
	Pools        []*Pool
	Endpoints    []*Endpoint
	// Owners is the section owners; nil without it.
	Owners  *Owners
	Systems []*System
	// LinksFor are the agents that read links; nil – the builder alone.
	LinksFor []string
	// refs are the parsed references of the secrets, by secret name.
	refs map[string]secret.Ref
}

// Ref returns the parsed reference of a secret of the file.
func (d *Desired) Ref(name string) (secret.Ref, bool) {
	r, ok := d.refs[name]
	return r, ok
}

// CheckEnv is what the static check needs from the installation.
type CheckEnv struct {
	// BackendOn says whether a backend of secrets is on in this core (file needs CHARTER_SECRETS_DIR).
	BackendOn func(backend string) bool
	// StepTimeout bounds call_timeout: at most a minute less than a step.
	StepTimeout time.Duration
	// PackageRefs are the refs the latest published packages declare: part of the set of the naming rule.
	PackageRefs []string
}

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	tokenRe  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	fnRe     = regexp.MustCompile(`^[A-Za-z0-9_.:/-]+$`)
	badHeads = []string{"host", "cookie", "content-length", "connection", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade"}
)

// Check checks the whole file statically and builds the registry it describes. Every problem comes at
// once; nothing here reads a secret or goes to the network.
func Check(f *File, env CheckEnv) (*Desired, *Error) {
	if env.StepTimeout == 0 {
		env.StepTimeout = 10 * time.Minute
	}
	var ps []Problem
	add := func(path, format string, args ...any) {
		ps = append(ps, Problem{Path: path, Msg: fmt.Sprintf(format, args...)})
	}
	if f.APIVersion != "charter.dev/v1" {
		add("apiVersion", "must be charter.dev/v1")
	}
	if f.Kind != "Integrations" {
		add("kind", "must be Integrations")
	}
	if !nameRe.MatchString(f.Metadata.ID) {
		add("metadata.id", "must be [a-z][a-z0-9-]*")
	}
	d := &Desired{Source: f.Metadata.ID, refs: map[string]secret.Ref{}}

	secrets := map[string]*Secret{}
	for i, fs := range f.Secrets {
		p := fmt.Sprintf("secrets[%d]", i)
		if !nameRe.MatchString(fs.Name) {
			add(p+".name", "must be [a-z][a-z0-9-]*")
		} else if secrets[fs.Name] != nil {
			add(p+".name", "secret %s is named twice", fs.Name)
		}
		s := &Secret{Name: fs.Name, Owner: OwnerFile, Ref: fs.Ref}
		r, err := secret.ParseRef(fs.Ref)
		switch {
		case err != nil:
			add(p+".ref", "%v", err)
		case r.Supported() != nil:
			add(p+".ref", "%v", r.Supported())
		case env.BackendOn != nil && !env.BackendOn(r.Backend):
			add(p+".ref", "backend %s is off%s", r.Backend, backendHint(r.Backend))
		default:
			s.RefCanonical = r.Canonical()
			d.refs[fs.Name] = r
		}
		if o, err := OriginOnly(fs.Origin); err != nil {
			add(p+".origin", "%v", err)
		} else {
			s.Origin = o
		}
		if fs.Name != "" && secrets[fs.Name] == nil {
			secrets[fs.Name] = s
			d.Secrets = append(d.Secrets, s)
		}
	}
	// a template must not stand for a value another reference names with another origin
	for i, a := range d.Secrets {
		ra, ok := d.refs[a.Name]
		if !ok || !ra.Template {
			continue
		}
		for _, b := range d.Secrets {
			rb, ok := d.refs[b.Name]
			if !ok || a == b || a.Origin == b.Origin || a.Origin == "" {
				continue
			}
			if overlap(ra, rb) {
				add(fmt.Sprintf("secrets[%d].ref", i), "the template %s also names %s, which is bound to %s", ra, rb, b.Origin)
			}
		}
	}

	servers := map[string]*Server{}
	direct := map[string]string{}
	var gateway string
	for i, fsv := range f.Servers {
		p := fmt.Sprintf("mcp_servers[%d]", i)
		if !nameRe.MatchString(fsv.Name) {
			add(p+".name", "must be [a-z][a-z0-9-]*")
		} else if servers[fsv.Name] != nil {
			add(p+".name", "server %s is named twice", fsv.Name)
		}
		s := &Server{Name: fsv.Name, Owner: OwnerFile, URL: fsv.URL, Separator: "-", Read: map[string][]string{},
			CallTimeout: DefaultCallTimeout, MaxResultBytes: DefaultMaxResultBytes, ListTTL: DefaultListTTL}
		if u, err := url.Parse(fsv.URL); err != nil || u.RawQuery != "" || u.Fragment != "" {
			add(p+".url", "an address without a query or fragment")
		} else if o, err := Origin(fsv.URL); err != nil {
			add(p+".url", "%v", err)
		} else {
			s.Origin = o
		}
		switch {
		case !fsv.Refs.Set:
			add(p+".refs", `refs is "*" (a gateway) or a list of refs`)
		case fsv.Refs.All:
			s.Gateway = true
			if gateway != "" {
				add(p+".refs", `only one gateway (refs: "*") per installation, %s is one`, gateway)
			}
			gateway = fsv.Name
		case len(fsv.Refs.List) == 0:
			add(p+".refs", "a server serves at least one ref")
		default:
			for j, ref := range fsv.Refs.List {
				if !nameRe.MatchString(ref) {
					add(fmt.Sprintf("%s.refs[%d]", p, j), "a ref is [a-z][a-z0-9-]*")
					continue
				}
				if ref == ScriptRef || ref == CoreRef {
					add(fmt.Sprintf("%s.refs[%d]", p, j), "ref %s is reserved for the core", ref)
					continue
				}
				if other, ok := direct[ref]; ok && other != fsv.Name {
					add(fmt.Sprintf("%s.refs[%d]", p, j), "ref %s is served by server %s already", ref, other)
					continue
				}
				direct[ref] = fsv.Name
				if !slices.Contains(s.Refs, ref) {
					s.Refs = append(s.Refs, ref)
				}
			}
		}
		if fsv.Naming != nil {
			if sep := fsv.Naming.Separator; len(sep) != 1 || !strings.Contains("-_./", sep) {
				add(p+".naming.separator", "one character of - _ . /")
			} else {
				s.Separator = sep
			}
		}
		s.Auth = Auth{Type: fsv.Auth.Type, Header: fsv.Auth.Header, Scheme: fsv.Auth.Scheme, Secret: fsv.Auth.Secret, Fallback: fsv.Auth.Fallback}
		checkAuth(p+".auth", fsv.Auth, secrets, d.refs, s.Origin, add)
		refsAll := slices.Clone(fsv.Refs.List)
		readRefs := make([]string, 0, len(fsv.Read))
		for ref := range fsv.Read {
			readRefs = append(readRefs, ref)
		}
		sort.Strings(readRefs)
		for _, ref := range readRefs {
			fns := fsv.Read[ref]
			rp := p + ".read." + ref
			if !nameRe.MatchString(ref) {
				add(rp, "a ref is [a-z][a-z0-9-]*")
				continue
			}
			if !s.Gateway && !slices.Contains(refsAll, ref) {
				add(rp, "ref %s is not among the refs of the server", ref)
			}
			var keep []string
			for _, fn := range fns {
				if fn == "*" || strings.Contains(fn, "*") {
					add(rp, `"*" is not allowed in read: name the functions to read`)
					continue
				}
				if !fnRe.MatchString(fn) {
					add(rp, "function %q is not a function name", fn)
					continue
				}
				if !slices.Contains(keep, fn) {
					keep = append(keep, fn)
				}
			}
			sort.Strings(keep)
			s.Read[ref] = keep
		}
		switch {
		case !fsv.Agents.Set || fsv.Agents.Any:
			s.AnyAgent = true
		default:
			s.Agents = []string{}
			for j, a := range fsv.Agents.List {
				if !nameRe.MatchString(a) {
					add(fmt.Sprintf("%s.agents[%d]", p, j), "an agent name is [a-z][a-z0-9-]*")
					continue
				}
				if !slices.Contains(s.Agents, a) {
					s.Agents = append(s.Agents, a)
				}
			}
			sort.Strings(s.Agents)
		}
		maxCall := env.StepTimeout - time.Minute
		if fsv.CallTimeout != "" {
			if dur, err := time.ParseDuration(fsv.CallTimeout); err != nil || dur < MinCallTimeout || dur > maxCall {
				add(p+".call_timeout", "a duration from 1s to %s (a minute less than a step)", maxCall)
			} else {
				s.CallTimeout = dur
			}
		}
		if n := fsv.MaxResultBytes; n != nil {
			if *n < MinResultBytes || *n > MaxResultBytes {
				add(p+".max_result_bytes", "from %d to %d", MinResultBytes, MaxResultBytes)
			} else {
				s.MaxResultBytes = *n
			}
		}
		if fsv.ListTTL != "" {
			if dur, err := time.ParseDuration(fsv.ListTTL); err != nil || dur < MinListTTL || dur > MaxListTTL {
				add(p+".list_ttl", "a duration from 10s to 1h")
			} else {
				s.ListTTL = dur
			}
		}
		if fsv.Name != "" && servers[fsv.Name] == nil {
			servers[fsv.Name] = s
			d.Servers = append(d.Servers, s)
		}
	}
	snap := NewSnapshot(Snapshot{Servers: servers})

	type grant struct{ agent, server, ref, function string }
	vias := map[grant]string{}
	for i, fa := range f.Access {
		p := fmt.Sprintf("access[%d]", i)
		if !nameRe.MatchString(fa.Agent) {
			add(p+".agent", "an agent name is [a-z][a-z0-9-]*")
		}
		srv := servers[fa.Server]
		if srv == nil {
			add(p+".server", "no server %q in this file", fa.Server)
		}
		if !nameRe.MatchString(fa.Ref) {
			add(p+".ref", "a ref is [a-z][a-z0-9-]*")
		} else if srv != nil {
			if got, ok := snap.Resolve(fa.Ref); !ok || got.Name != srv.Name {
				leads := "no server"
				if ok {
					leads = "server " + got.Name
				}
				add(p+".ref", "ref %s leads to %s, not to %s", fa.Ref, leads, srv.Name)
			}
		}
		via := fa.Via
		if via == "" {
			via = ViaAction
		}
		if via != ViaAction && via != ViaLoop {
			add(p+".via", "action or loop")
		}
		approval := fa.Approval
		if approval == "" {
			approval = ApprovalRequired
		}
		if approval != ApprovalRequired && approval != ApprovalAny {
			add(p+".approval", "required or any")
		}
		if fa.InShadow && (via != ViaAction || approval != ApprovalAny) {
			add(p+".in_shadow", "only with via: action and approval: any: a run in shadow asks nobody")
		}
		if len(fa.Functions) == 0 {
			add(p+".functions", "name at least one function")
		}
		for _, fn := range fa.Functions {
			if strings.Contains(fn, "*") {
				add(p+".functions", `"*" is not allowed in access: name the functions`)
				continue
			}
			if !fnRe.MatchString(fn) {
				add(p+".functions", "function %q is not a function name", fn)
				continue
			}
			g := grant{fa.Agent, fa.Server, fa.Ref, fn}
			if prev, ok := vias[g]; ok {
				if prev != via {
					add(p+".via", "access of %s to %s.%s is given with via %s and %s: choose one", fa.Agent, fa.Ref, fn, prev, via)
				}
				continue
			}
			vias[g] = via
			d.Access = append(d.Access, Access{Agent: fa.Agent, Server: fa.Server, Ref: fa.Ref, Function: fn, Via: via, Approval: approval, InShadow: fa.InShadow, Owner: OwnerFile})
		}
	}

	// the naming rule: a ref with the separator must not be a prefix of another ref the server serves
	set := map[string]bool{}
	for _, s := range d.Servers {
		for ref := range s.Read {
			set[ref] = true
		}
	}
	for _, a := range d.Access {
		set[a.Ref] = true
	}
	for _, ref := range env.PackageRefs {
		set[ref] = true
	}
	for i, s := range d.Servers {
		if !s.Prefixed() {
			continue
		}
		var served []string
		for ref := range set {
			if got, ok := snap.Resolve(ref); ok && got == s {
				served = append(served, ref)
			}
		}
		sort.Strings(served)
		for _, a := range served {
			for _, b := range served {
				if a != b && strings.HasPrefix(b, a+s.Separator) {
					add(fmt.Sprintf("mcp_servers[%d].naming.separator", i), "refs %s and %s cannot be told apart with separator %q", a, b, s.Separator)
				}
			}
		}
	}
	seenSources := map[string]bool{}
	for i, fs := range f.SkillSources {
		p := fmt.Sprintf("skill_sources[%d]", i)
		src := &SkillSource{Name: fs.Name, Owner: OwnerFile, URL: fs.URL, Auth: SkillAuth(fs.Auth)}
		if !nameRe.MatchString(fs.Name) {
			add(p+".name", "lower-case letters, digits and dashes")
		} else if seenSources[fs.Name] {
			add(p+".name", "skill source %s is named twice", fs.Name)
		}
		seenSources[fs.Name] = true
		if u, err := url.Parse(fs.URL); err != nil || u.RawQuery != "" || u.Fragment != "" {
			add(p+".url", "an address without a query or fragment")
		} else if o, err := Origin(fs.URL); err != nil {
			add(p+".url", "%v", err)
		} else {
			src.Origin = o
		}
		switch fs.Auth.Type {
		case "none":
			if fs.Auth.Secret != "" || fs.Auth.Username != "" {
				add(p+".auth", "auth none takes no secret")
			}
		case "basic":
			s := secrets[fs.Auth.Secret]
			switch {
			case fs.Auth.Secret == "":
				add(p+".auth.secret", "auth basic needs a secret")
			case s == nil:
				add(p+".auth.secret", "no secret %q in this file", fs.Auth.Secret)
			case d.refs[fs.Auth.Secret].Template:
				add(p+".auth.secret", "secret %s has {agent} in its ref: a skill source reads one key", fs.Auth.Secret)
			case src.Origin != "" && s.Origin != src.Origin:
				add(p+".auth.secret", "secret %s is bound to %s, the skill source is at %s", fs.Auth.Secret, s.Origin, src.Origin)
			}
			if fs.Auth.Username == "" {
				add(p+".auth.username", "auth basic needs a user name")
			}
		default:
			add(p+".auth.type", "none or basic")
		}
		if fs.Agents.Set && !fs.Agents.Any {
			src.Agents = append([]string{}, fs.Agents.List...)
		} else {
			src.AnyAgent = true
		}
		d.SkillSources = append(d.SkillSources, src)
	}
	seenPools := map[string]bool{}
	for i, fp := range f.Scripts.Pools {
		p := fmt.Sprintf("scripts.pools[%d]", i)
		if !nameRe.MatchString(fp.Name) {
			add(p+".name", "lower-case letters, digits and dashes")
		} else if seenPools[fp.Name] {
			add(p+".name", "pool %s is named twice", fp.Name)
		}
		seenPools[fp.Name] = true
		pool := &Pool{Name: fp.Name, Owner: OwnerFile}
		if fp.Agents.Set && !fp.Agents.Any {
			pool.Agents = append([]string{}, fp.Agents.List...)
		} else {
			pool.AnyAgent = true
		}
		d.Pools = append(d.Pools, pool)
	}
	validateEndpoints(f, d, secrets, add)
	validateOwners(f, d, add)
	validateSystems(f, d, env.StepTimeout-time.Minute, add)
	if f.LinksFor != nil {
		d.LinksFor = []string{}
		for i, a := range *f.LinksFor {
			if !nameRe.MatchString(a) {
				add(fmt.Sprintf("links_for[%d]", i), "the name of an agent")
			} else if !slices.Contains(d.LinksFor, a) {
				d.LinksFor = append(d.LinksFor, a)
			}
		}
		sort.Strings(d.LinksFor)
	}
	if len(ps) > 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "the integrations file has problems", ps...)
	}
	sort.Slice(d.Access, func(i, j int) bool { return accessLess(d.Access[i], d.Access[j]) })
	return d, nil
}

func accessLess(a, b Access) bool {
	if a.Agent != b.Agent {
		return a.Agent < b.Agent
	}
	if a.Server != b.Server {
		return a.Server < b.Server
	}
	if a.Ref != b.Ref {
		return a.Ref < b.Ref
	}
	return a.Function < b.Function
}

func backendHint(b string) string {
	switch b {
	case secret.BackendFile:
		return ": set CHARTER_SECRETS_DIR"
	case secret.BackendDB:
		return ": set CHARTER_SECRETS_KEY"
	case secret.BackendVault:
		return ": set CHARTER_VAULT_ADDR"
	}
	return ""
}

// checkAuth checks the auth of a server against the secrets of the file.
func checkAuth(p string, a FileAuth, secrets map[string]*Secret, refs map[string]secret.Ref, origin string, add func(string, string, ...any)) {
	switch a.Type {
	case AuthNone:
		if a.Secret != "" || a.Fallback != "" {
			add(p, "auth none takes no secret")
		}
		return
	case AuthHeader, AuthAgentHeader:
	default:
		add(p+".type", "none, header or agent_header")
		return
	}
	if a.Header != "" {
		low := strings.ToLower(a.Header)
		if !tokenRe.MatchString(a.Header) || slices.Contains(badHeads, low) || strings.HasPrefix(low, "proxy-") {
			add(p+".header", "header %q cannot carry a key", a.Header)
		}
	}
	check := func(field, name string, template bool) {
		s := secrets[name]
		if s == nil {
			add(p+"."+field, "no secret %q in this file", name)
			return
		}
		r, ok := refs[name]
		if ok && r.Template != template {
			if template {
				add(p+"."+field, "secret %s of agent_header has no {agent} in its ref", name)
			} else {
				add(p+"."+field, "secret %s has {agent} in its ref: only agent_header reads a key per agent", name)
			}
		}
		if origin != "" && s.Origin != "" && s.Origin != origin {
			add(p+"."+field, "secret %s is bound to %s, the server is at %s", name, s.Origin, origin)
		}
	}
	if a.Secret == "" {
		add(p+".secret", "auth %s needs a secret", a.Type)
	} else {
		check("secret", a.Secret, a.Type == AuthAgentHeader)
	}
	if a.Fallback != "" {
		if a.Type != AuthAgentHeader {
			add(p+".fallback", "only agent_header has a fallback")
		} else {
			check("fallback", a.Fallback, false)
		}
	}
}

// overlap says whether a template stands for a value the other reference names too.
func overlap(tpl, other secret.Ref) bool {
	if tpl.Backend != other.Backend {
		return false
	}
	if !other.Template {
		return tpl.Pattern().MatchString(other.Canonical())
	}
	return tpl.Pattern().MatchString(other.Expand("x").Canonical()) || other.Pattern().MatchString(tpl.Expand("x").Canonical())
}

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// validateOwners checks the section owners: domain suffixes, networks, ports and the pool of code a
// model wrote, which has to be a pool of the file.
func validateOwners(f *File, d *Desired, add func(path, format string, args ...any)) {
	fo := f.Owners
	if fo == nil {
		return
	}
	o := &Owners{Enabled: fo.Enabled, AllowHTTP: fo.AllowHTTP, GeneratedPool: fo.GeneratedPool, Changes: fo.Changes}
	for name, list := range map[string][]string{"allow": fo.Hosts.Allow, "deny": fo.Hosts.Deny} {
		for i, h := range list {
			h = strings.ToLower(strings.TrimPrefix(h, "*."))
			if !domainRe.MatchString(h) || !strings.Contains(h, ".") && h != "localhost" {
				add(fmt.Sprintf("owners.hosts.%s[%d]", name, i), "a domain like example.com: it names the domain and its subdomains")
				continue
			}
			if name == "allow" {
				o.HostsAllow = append(o.HostsAllow, h)
			} else {
				o.HostsDeny = append(o.HostsDeny, h)
			}
		}
	}
	for i, c := range fo.PrivateNetworks {
		if _, n, err := net.ParseCIDR(c); err != nil {
			add(fmt.Sprintf("owners.private_networks[%d]", i), "a network like 10.20.0.0/16")
		} else {
			o.PrivateNetworks = append(o.PrivateNetworks, n.String())
		}
	}
	for i, p := range fo.Ports {
		if p < 1 || p > 65535 {
			add(fmt.Sprintf("owners.ports[%d]", i), "a port 1..65535")
		} else if p != 443 && !slices.Contains(o.Ports, p) {
			o.Ports = append(o.Ports, p)
		}
	}
	if o.GeneratedPool != "" && !slices.ContainsFunc(d.Pools, func(p *Pool) bool { return p.Name == o.GeneratedPool }) {
		add("owners.generated_pool", "no pool %s in scripts.pools", o.GeneratedPool)
	}
	if o.Changes && !o.Enabled {
		add("owners.changes", "only with enabled: true")
	}
	sort.Strings(o.HostsAllow)
	sort.Strings(o.HostsDeny)
	sort.Strings(o.PrivateNetworks)
	sort.Ints(o.Ports)
	d.Owners = o
}
