package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// NoRevision is the revision of a registry nothing was applied to yet.
const NoRevision = "none"

// revServer is a server as the revision sees it: what the file says, normalized, never statuses.
type revServer struct {
	Name           string              `json:"name"`
	URL            string              `json:"url"`
	Origin         string              `json:"origin"`
	Gateway        bool                `json:"gateway"`
	Refs           []string            `json:"refs"`
	Separator      string              `json:"separator"`
	Auth           Auth                `json:"auth"`
	Read           map[string][]string `json:"read"`
	AnyAgent       bool                `json:"any_agent"`
	Agents         []string            `json:"agents"`
	CallTimeoutMS  int64               `json:"call_timeout_ms"`
	MaxResultBytes int                 `json:"max_result_bytes"`
	ListTTLS       int64               `json:"list_ttl_s"`
}

type revSecret struct {
	Name   string `json:"name"`
	Ref    string `json:"ref"`
	Origin string `json:"origin"`
}

type revAccess struct {
	Agent    string `json:"agent"`
	Server   string `json:"server"`
	Ref      string `json:"ref"`
	Function string `json:"function"`
	Via      string `json:"via"`
	Approval string `json:"approval"`
	InShadow bool   `json:"in_shadow,omitempty"` // left out when false: revisions of before stay
}

func serverRev(s *Server) revServer {
	refs := append([]string{}, s.Refs...)
	sort.Strings(refs)
	agents := append([]string{}, s.Agents...)
	sort.Strings(agents)
	read := map[string][]string{}
	for k, v := range s.Read {
		fns := append([]string{}, v...)
		sort.Strings(fns)
		read[k] = fns
	}
	return revServer{Name: s.Name, URL: s.URL, Origin: s.Origin, Gateway: s.Gateway, Refs: refs, Separator: s.Separator, Auth: s.Auth,
		Read: read, AnyAgent: s.AnyAgent, Agents: agents, CallTimeoutMS: s.CallTimeout.Milliseconds(), MaxResultBytes: s.MaxResultBytes,
		ListTTLS: int64(s.ListTTL.Seconds())}
}

// Revision is the sha256 of the canonical JSON of the objects a source owns: servers, secrets without
// values and access, sorted. It depends on refs as written and normalized origins, never on the
// environment of a replica, statuses or generations.
func Revision(source string, servers []*Server, secrets []*Secret, access []Access, skills []*SkillSource, pools []*Pool, endpoints []*Endpoint, owners *Owners, systems []*System, linksFor []string) string {
	doc := struct {
		Source  string      `json:"source"`
		Servers []revServer `json:"servers"`
		Secrets []revSecret `json:"secrets"`
		Access  []revAccess `json:"access"`
		// only with skill sources and pools: a file without them keeps the revision it had
		Skills []SkillSource `json:"skill_sources,omitempty"`
		Pools  []Pool        `json:"script_pools,omitempty"`
		// only with endpoints: a file without them keeps the revision it had
		Endpoints []Endpoint `json:"http_endpoints,omitempty"`
		// only with the section owners
		Owners *Owners `json:"owners,omitempty"`
		// only with systems
		Systems []*System `json:"systems,omitempty"`
		// only with links_for
		LinksFor *[]string `json:"links_for,omitempty"`
	}{Owners: owners, Source: source, Servers: []revServer{}, Secrets: []revSecret{}, Access: []revAccess{}}
	if linksFor != nil {
		doc.LinksFor = &linksFor
	}
	doc.Systems = append(doc.Systems, systems...)
	sort.Slice(doc.Systems, func(i, j int) bool { return doc.Systems[i].Name < doc.Systems[j].Name })
	for _, p := range pools {
		c := Pool{Name: p.Name, Owner: p.Owner, AnyAgent: p.AnyAgent, Agents: append([]string{}, p.Agents...)}
		sort.Strings(c.Agents)
		doc.Pools = append(doc.Pools, c)
	}
	sort.Slice(doc.Pools, func(i, j int) bool { return doc.Pools[i].Name < doc.Pools[j].Name })
	for _, e := range endpoints {
		c := Endpoint{Name: e.Name, Owner: e.Owner, Origin: e.Origin, Auth: e.Auth, Prefixes: append([]string{}, e.Prefixes...),
			AnyAgent: e.AnyAgent, Agents: append([]string{}, e.Agents...)}
		sort.Strings(c.Prefixes)
		sort.Strings(c.Agents)
		doc.Endpoints = append(doc.Endpoints, c)
	}
	sort.Slice(doc.Endpoints, func(i, j int) bool { return doc.Endpoints[i].Name < doc.Endpoints[j].Name })
	for _, s := range skills {
		c := *s
		c.Agents = append([]string{}, s.Agents...)
		sort.Strings(c.Agents)
		doc.Skills = append(doc.Skills, c)
	}
	sort.Slice(doc.Skills, func(i, j int) bool { return doc.Skills[i].Name < doc.Skills[j].Name })
	for _, s := range servers {
		doc.Servers = append(doc.Servers, serverRev(s))
	}
	sort.Slice(doc.Servers, func(i, j int) bool { return doc.Servers[i].Name < doc.Servers[j].Name })
	for _, s := range secrets {
		doc.Secrets = append(doc.Secrets, revSecret{Name: s.Name, Ref: s.Ref, Origin: s.Origin})
	}
	sort.Slice(doc.Secrets, func(i, j int) bool { return doc.Secrets[i].Name < doc.Secrets[j].Name })
	sorted := append([]Access{}, access...)
	sort.Slice(sorted, func(i, j int) bool { return accessLess(sorted[i], sorted[j]) })
	for _, a := range sorted {
		doc.Access = append(doc.Access, revAccess{Agent: a.Agent, Server: a.Server, Ref: a.Ref, Function: a.Function, Via: a.Via, Approval: a.Approval, InShadow: a.InShadow})
	}
	b, _ := json.Marshal(doc) // maps marshal with sorted keys
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
