package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/secret"
)

// Caller is who applies a file. The platform role (people of the platform, agentd integrations apply)
// may bind references to origins; a token of CHARTER_REGISTRY_APPLIERS applies only what is bound.
type Caller struct {
	Name     string
	Platform bool
	// Account is the account of the caller for the audit; uuid.Nil for a service token or agentd.
	Account uuid.UUID
}

// BindingChange is a reference bound or bound again by an apply.
type BindingChange struct {
	Ref    string `json:"ref"`
	Origin string `json:"origin,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

// bindingPlan is what an apply does to the bindings of references to origins.
type bindingPlan struct {
	bound        []BindingChange
	rebound      []BindingChange
	unreferenced []string
	// pairs are the references bound before this apply to the origin the file names: only these are read
	// and checked over the network.
	pairs map[string]bool
}

// planBindings compares the references of the file with the bindings: new ones, ones bound elsewhere,
// bindings the file does not name.
func planBindings(d *Desired, bindings map[string]Binding) bindingPlan {
	p := bindingPlan{pairs: map[string]bool{}}
	seen := map[string]bool{}
	for _, s := range d.Secrets {
		r, ok := d.refs[s.Name]
		if !ok {
			continue
		}
		c := r.Canonical()
		if seen[c] {
			continue
		}
		seen[c] = true
		b, ok := bindings[c]
		switch {
		case !ok:
			p.bound = append(p.bound, BindingChange{Ref: c, Origin: s.Origin})
		case b.Origin != s.Origin:
			p.rebound = append(p.rebound, BindingChange{Ref: c, From: b.Origin, To: s.Origin})
		default:
			p.pairs[c] = true
		}
	}
	for c := range bindings {
		if !seen[c] {
			p.unreferenced = append(p.unreferenced, c)
		}
	}
	sort.Strings(p.unreferenced)
	return p
}

// rights refuses what the caller may not do, before anything is read or sent: new bindings, origin
// changes, takeover and unbind are for the platform; a prune of a token needs a revision.
func rights(who Caller, opt Options, p bindingPlan) *Error {
	if who.Platform {
		return nil
	}
	switch {
	case opt.Takeover:
		return refuse(http.StatusForbidden, "takeover_forbidden", "taking the registry over from another source is for the platform team")
	case opt.Unbind:
		return refuse(http.StatusForbidden, "unbind_forbidden", "removing bindings of secrets is for the platform team")
	case opt.Prune && opt.Revision == "" && opt.Expect == "":
		return refuse(http.StatusUnprocessableEntity, "prune_needs_revision", "a token prunes only with --revision or --expect")
	case len(p.rebound) > 0:
		var ps []Problem
		for _, b := range p.rebound {
			ps = append(ps, Problem{Path: b.Ref, Msg: "bound to " + b.From + ", the file says " + b.To})
		}
		return refuse(http.StatusForbidden, "origin_change_forbidden", "binding a secret to another origin is for the platform team", ps...)
	case len(p.bound) > 0:
		var ps []Problem
		for _, b := range p.bound {
			ps = append(ps, Problem{Path: b.Ref, Msg: "a new binding to " + b.Origin})
		}
		return refuse(http.StatusForbidden, "binding_forbidden", "a new binding of a secret is for the platform team", ps...)
	}
	return nil
}

// twoRefs finds references that read one value: env:X with X_FILE and a file: reference to the same
// file. They stay two bindings; the warning lets people see it.
func twoRefs(d *Desired, dir string) []string {
	if dir == "" {
		return nil
	}
	files := map[string]string{}
	for _, s := range d.Secrets {
		if r, ok := d.refs[s.Name]; ok && r.Backend == secret.BackendFile && !r.Template {
			files[filepath.Clean(filepath.Join(dir, r.Path))] = r.Canonical()
		}
	}
	var out []string
	for _, s := range d.Secrets {
		r, ok := d.refs[s.Name]
		if !ok || r.Backend != secret.BackendEnv || r.Template {
			continue
		}
		if f := os.Getenv(r.Path + "_FILE"); f != "" {
			if other, ok := files[filepath.Clean(f)]; ok {
				w := "one value, two refs: " + r.Canonical() + " and " + other
				if !slices.Contains(out, w) {
					out = append(out, w)
				}
			}
		}
	}
	return out
}
