package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Reasons the model sees for a declared tool it cannot use in the step.
const (
	NoteServerUnavailable = "server unavailable"
	NoteFunctionGone      = "function gone"
	NoteNoKey             = "no key"
	NoteNameClash         = "name clash"
	NoteShadow            = "the agent is in shadow, the call is not made"
)

// List returns what the scope may call and what it may not, with reasons. A declared tool the policy
// hides is left out silently; one the step cannot use for a failure or in shadow is named with its reason.
func (g *Guard) List(ctx context.Context, s driver.ToolScope) (driver.ToolList, error) {
	var out driver.ToolList
	// a run the installation does not let call tools sees none: the model is not offered what it
	// would be refused
	if err := g.entitled(ctx, s, "*", false); err != nil {
		var de *DeniedError
		if errors.As(err, &de) {
			return out, nil
		}
		return out, err
	}
	var others []string
	for _, decl := range s.Declared {
		if isScript(decl) {
			out.Defs = append(out.Defs, g.scriptDefs(ctx, s, decl)...)
			continue
		}
		others = append(others, decl)
	}
	if len(others) == 0 {
		sort.Slice(out.Defs, func(i, j int) bool { return out.Defs[i].Name < out.Defs[j].Name })
		return out, nil
	}
	if nc := g.NotConfigured(); nc != nil {
		return driver.ToolList{}, nc
	}
	snap := g.snapshotOf(s)
	type listed struct {
		defs []driver.ToolDef
		err  error
		key  bool
	}
	byServer := map[string]*listed{}
	note := func(tool, reason string) {
		if !slices.ContainsFunc(out.Unavailable, func(n driver.ToolNote) bool { return n.Tool == tool }) {
			out.Unavailable = append(out.Unavailable, driver.ToolNote{Tool: tool, Reason: reason})
		}
	}
	seen := map[string]bool{}
	for _, d := range out.Defs {
		seen[d.Name] = true
	}
	add := func(d driver.ToolDef) {
		if !seen[d.Name] {
			seen[d.Name] = true
			out.Defs = append(out.Defs, d)
		}
	}
	for _, decl := range others {
		ref, fn := integration.SplitTool(decl)
		if snap.BySystem(keyOf(ctx, s), s.TrialObject, ref, fn) {
			defs, notes := g.listSystem(ctx, snap, s, ref, fn)
			for _, d := range defs {
				add(d)
			}
			for _, n := range notes {
				note(n.Tool, n.Reason)
			}
			continue
		}
		srv, ok := snap.Resolve(ref)
		if !ok {
			g.event(ctx, s, EventNotConnected, map[string]any{"function": decl, "ref": ref})
			return driver.ToolList{}, fmt.Errorf("%w: %s", driver.ErrNotConnected, decl)
		}
		if !srv.Admits(keyOf(ctx, s)) {
			continue // the server does not let the agent in: nothing to say to the model
		}
		l := byServer[srv.Name]
		if l == nil {
			l = &listed{}
			if err := g.key(ctx, snap, s, srv); err != nil {
				l.err, l.key = err, true
			} else if l.defs, l.err = g.list(ctx, srv, s.Agent); l.err != nil {
				g.event(ctx, s, EventServerUnavailable, map[string]any{"server": srv.Name, "reason": g.mask(ctx, l.err.Error())})
			}
			byServer[srv.Name] = l
		}
		if fn == "*" {
			if l.err != nil {
				note(decl, failure(l.key))
				continue
			}
			for _, d := range l.defs {
				r, f, ok := snap.RefOf(srv, d.Name)
				if !ok || r != ref {
					continue
				}
				if v := snap.Visible(keyOf(ctx, s), ref, f, path(s)); v.Reason == "" {
					add(g.def(ctx, ref+"."+f, d))
				} else if v.Reason == integration.ReasonAccessInvalid {
					g.event(ctx, s, EventAccessInvalid, map[string]any{"function": ref + "." + f, "granted_server": v.GrantedServer, "server": srv.Name})
				} else if v.Reason == integration.ReasonShadow {
					note(ref+"."+f, NoteShadow)
				}
			}
			continue
		}
		v := snap.Visible(keyOf(ctx, s), ref, fn, path(s))
		if v.Reason != "" {
			if v.Reason == integration.ReasonAccessInvalid {
				g.event(ctx, s, EventAccessInvalid, map[string]any{"function": decl, "granted_server": v.GrantedServer, "server": srv.Name})
			}
			if v.Reason == integration.ReasonShadow {
				note(decl, NoteShadow)
			}
			continue
		}
		if l.err != nil {
			note(decl, failure(l.key))
			continue
		}
		name := srv.ServerName(ref, fn)
		i := slices.IndexFunc(l.defs, func(d driver.ToolDef) bool { return d.Name == name })
		if i < 0 {
			g.event(ctx, s, EventFunctionGone, map[string]any{"function": decl, "server": srv.Name})
			note(decl, NoteFunctionGone)
			continue
		}
		add(g.def(ctx, decl, l.defs[i]))
	}
	// two tools the model would call by one name: neither is offered
	count := map[string]int{}
	for _, d := range out.Defs {
		count[modelName(d.Name)]++
	}
	defs := out.Defs[:0]
	for _, d := range out.Defs {
		if count[modelName(d.Name)] > 1 {
			ref, _ := integration.SplitTool(d.Name)
			server := ref
			if srv, ok := snap.Resolve(ref); ok {
				server = srv.Name
			}
			g.event(ctx, s, EventDenied, map[string]any{"function": d.Name, "server": server, "via": string(s.Via), "reason": NoteNameClash})
			note(d.Name, NoteNameClash)
			continue
		}
		defs = append(defs, d)
	}
	out.Defs = defs
	sort.Slice(out.Defs, func(i, j int) bool { return out.Defs[i].Name < out.Defs[j].Name })
	return out, nil
}

func failure(key bool) string {
	if key {
		return NoteNoKey
	}
	return NoteServerUnavailable
}

// def is what the model gets of a function: its package name, the masked description and its schema.
func (g *Guard) def(ctx context.Context, tool string, d driver.ToolDef) driver.ToolDef {
	schema := d.InputSchema
	if len(schema) == 0 {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	return driver.ToolDef{Name: tool, Description: g.mask(ctx, d.Description), InputSchema: g.cfg.Masker.In(ctx).JSON(schema), ReadOnlyHint: d.ReadOnlyHint}
}
