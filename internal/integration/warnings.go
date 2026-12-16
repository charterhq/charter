package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/charterhq/charter/internal/secret"
)

// HasKeys says whether the registry already knows an agent by this name: it has access, a server
// names it in agents, or a key by template holds a value for it. A new agent may not take such a name:
// it would get what is meant for another. The key is read live: a key of an agent nobody runs yet is in
// no cache. A failure to read is an error, never "no".
func (s *Snapshot) HasKeys(ctx context.Context, store *secret.Store, name string) (bool, error) {
	for _, a := range s.Access {
		if a.Agent == name {
			return true, nil
		}
	}
	for _, srv := range s.Servers {
		if !srv.AnyAgent && slices.Contains(srv.Agents, name) {
			return true, nil
		}
	}
	// a pool of script runners runs code of the agents it names: their names are taken like names with keys
	for _, p := range s.Pools {
		if slices.Contains(p.Agents, name) {
			return true, nil
		}
	}
	// an endpoint reads with a key of the installation: a new agent of a name it lets in would read too
	for _, e := range s.Endpoints {
		if slices.Contains(e.Agents, name) {
			return true, nil
		}
	}
	for _, srv := range s.Servers {
		if srv.Auth.Type != AuthAgentHeader {
			continue
		}
		sec, ok := s.SecretOf(srv.Auth.Secret)
		if !ok {
			continue
		}
		r, err := secret.ParseRef(sec.Ref)
		if err != nil || !r.Template {
			continue
		}
		_, err = store.Fresh(ctx, r.Expand(name))
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, secret.ErrNoValue):
		default:
			return false, fmt.Errorf("cannot check the keys of %s now: %w", name, err)
		}
	}
	return false, nil
}

// PackageWarnings are what publishing a package should know about this installation: refs no server
// serves, refs the agent sees nothing of, functions with side effects without access, actions without
// an approval the access needs, refs a server cannot tell apart. They never stop a publication.
func (s *Snapshot) PackageWarnings(agent string, scenarios []PublishedScenario) []string {
	var out []string
	add := func(format string, args ...any) {
		w := fmt.Sprintf(format, args...)
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	for _, sc := range scenarios {
		if slices.ContainsFunc(sc.Tools, func(t string) bool { return strings.HasPrefix(t, ScriptRef+".") }) && len(s.PoolsOf(agent)) == 0 {
			add("package scripts: no pool of runners (scripts.pools) takes calls of %s: the model is not offered them", agent)
		}
	}
	if s.Empty() {
		return out
	}
	a := PublishedAgent{Name: agent, Scenarios: scenarios}
	for _, ref := range a.Refs() {
		srv, ok := s.Resolve(ref)
		if !ok {
			add("ref %s: no server of this installation serves it", ref)
			continue
		}
		if !srv.Admits(agent) {
			add("ref %s: server %s does not let %s in (agents)", ref, srv.Name, agent)
		}
		for _, other := range append(slices.Clone(s.Refs), a.Refs()...) {
			if other != ref && srv.Prefixed() && strings.HasPrefix(other, ref+srv.Separator) {
				if got, ok := s.Resolve(other); ok && got == srv {
					add("refs %s and %s: server %s cannot tell them apart with separator %q", ref, other, srv.Name, srv.Separator)
				}
			}
		}
	}
	for _, sc := range scenarios {
		for _, t := range sc.Tools {
			ref, fn := SplitTool(t)
			srv, ok := s.Resolve(ref)
			if !ok || !srv.Admits(agent) {
				continue
			}
			if fn == "*" {
				if len(srv.Read[ref]) == 0 && !slices.ContainsFunc(s.Access, func(x Access) bool { return x.Agent == agent && x.Ref == ref }) {
					add("ref %s: %s sees no function of it: read lists none and no access is given; functions with side effects need access", ref, agent)
				}
				continue
			}
			if v := s.Visible(agent, ref, fn, PathLoop); v.Reason == ReasonNoAccess || v.Reason == ReasonAccessInvalid {
				add("%s: a function with side effects without access for the model loop of %s", t, agent)
			}
		}
		if !sc.Acts() {
			continue
		}
		ref, fn := SplitTool(sc.Action)
		srv, ok := s.Resolve(ref)
		if !ok || !srv.Admits(agent) {
			continue
		}
		v := s.Visible(agent, ref, fn, PathAction)
		switch {
		case v.Reason == ReasonNoAccess || v.Reason == ReasonAccessInvalid:
			add("%s: the action %s has no access for %s", sc.Name, sc.Action, agent)
		case v.Grant != nil && v.Grant.Approval == ApprovalRequired && !sc.Approval:
			add("%s: acts with %s without an approval, the access needs one (approval: required): it will be refused", sc.Name, sc.Action)
		}
	}
	sort.Strings(out)
	return out
}
