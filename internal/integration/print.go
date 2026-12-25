package integration

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// PrintResult prints the answer of an apply for people (agentctl and agentd integrations apply).
func PrintResult(w io.Writer, r *Result, dryRun bool) {
	if r.Skipped {
		fmt.Fprintf(w, "registry is not empty, skipped (revision %s)\n", r.BaseRevision)
		return
	}
	if r.Unchanged {
		fmt.Fprintf(w, "unchanged: the file is already applied, revision %s\n", r.Revision)
		return
	}
	mode := ""
	if dryRun {
		mode = " (dry run, nothing applied)"
	}
	fmt.Fprintf(w, "source %s, base %s -> %s%s\n\n", r.Source, r.BaseRevision, r.Revision, mode)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	d := r.Diff
	line := func(label string, items []string) {
		if len(items) > 0 {
			fmt.Fprintf(tw, "%s\t%s\n", label, strings.Join(items, "   "))
			label = ""
		}
	}
	var servers []string
	for _, n := range d.Servers.Added {
		servers = append(servers, "+ "+n)
	}
	for _, n := range d.Servers.Changed {
		servers = append(servers, "~ "+n)
	}
	for _, n := range d.Servers.Removed {
		servers = append(servers, "- "+n)
	}
	line("mcp_servers", servers)
	var systems []string
	for _, n := range d.Systems.Added {
		systems = append(systems, "+ "+n)
	}
	for _, n := range d.Systems.Changed {
		systems = append(systems, "~ "+n)
	}
	for _, n := range d.Systems.Removed {
		systems = append(systems, "- "+n)
	}
	line("systems", systems)
	label := "secrets"
	for _, n := range d.Secrets.Added {
		fmt.Fprintf(tw, "%s\t+ %s\n", label, n)
		label = ""
	}
	for _, n := range d.Secrets.Changed {
		fmt.Fprintf(tw, "%s\t~ %s\n", label, n)
		label = ""
	}
	for _, n := range d.Secrets.Removed {
		fmt.Fprintf(tw, "%s\t- %s\n", label, n)
		label = ""
	}
	for _, b := range d.Secrets.Bound {
		fmt.Fprintf(tw, "%s\t  new binding %s -> %s\n", label, b.Ref, b.Origin)
		label = ""
	}
	for _, b := range d.Secrets.Rebound {
		fmt.Fprintf(tw, "%s\t  rebound %s %s -> %s\n", label, b.Ref, b.From, b.To)
		label = ""
	}
	label = "access"
	for _, a := range d.Access.Added {
		shadow := ""
		if a.InShadow {
			shadow = ", ACTS IN SHADOW"
		}
		fmt.Fprintf(tw, "%s\t+ %s %s.%s (via %s, approval %s%s)\n", label, a.Agent, a.Ref, a.Function, a.Via, a.Approval, shadow)
		label = ""
	}
	for _, a := range d.Access.Removed {
		fmt.Fprintf(tw, "%s\t- %s %s.%s (via %s)\n", label, a.Agent, a.Ref, a.Function, a.Via)
		label = ""
	}
	for _, a := range d.Access.Invalidated {
		fmt.Fprintf(tw, "%s\t! invalid after apply: %s %s %s.%s (ref %s now leads to %s)\n", label, a.Agent, a.Server, a.Ref, a.Function, a.Ref, orNone(a.LeadsTo))
		label = ""
	}
	if len(d.ReadDescriptionsChanged) > 0 {
		fmt.Fprintf(tw, "read\t~ descriptions changed: %s\n", strings.Join(d.ReadDescriptionsChanged, ", "))
	}
	_ = tw.Flush()
	if len(r.Secrets) > 0 {
		fmt.Fprintf(w, "\nsecret refs\n")
		tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		for _, s := range r.Secrets {
			extra := s.Reason
			if len(s.FallbackAgents) > 0 {
				extra = strings.TrimSpace(extra + "  fallback: " + strings.Join(s.FallbackAgents, ", "))
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", s.Name, s.Ref, s.Status, extra)
		}
		_ = tw.Flush()
	}
	var mutating []string
	for _, s := range r.Servers {
		if len(s.Mutating) > 0 {
			mutating = append(mutating, fmt.Sprintf("  %s: %s", s.Name, strings.Join(s.Mutating, ", ")))
		}
		if s.Status != "ok" {
			mutating = append(mutating, fmt.Sprintf("  %s: %s %s", s.Name, s.Status, s.Reason))
		}
	}
	if len(mutating) > 0 {
		fmt.Fprintf(w, "\nservers, functions with side effects\n%s\n", strings.Join(mutating, "\n"))
	}
	if len(r.Agents) > 0 {
		fmt.Fprintf(w, "\nagents\n")
		for _, a := range r.Agents {
			fmt.Fprintf(w, "  %-16s declared %d   visible loop %d / action %d", a.Agent, len(a.Declared), len(a.Visible[PathLoop]), len(a.Visible[PathAction]))
			if len(a.Missing) > 0 {
				fmt.Fprintf(w, "   missing: %s", strings.Join(a.Missing, ", "))
			}
			fmt.Fprintln(w)
			for _, x := range a.ActsWithoutApproval {
				denied := ""
				if x.DeniedByApprovalRequired {
					denied = " (denied: approval required)"
				}
				fmt.Fprintf(w, "  %-16s acts without approval: %s %s%s\n", "", x.Scenario, x.Function, denied)
			}
		}
	}
	if len(r.LoopAccess) > 0 {
		fmt.Fprintf(w, "\nloop access (approval does not apply)\n")
		for _, a := range r.LoopAccess {
			fmt.Fprintf(w, "  %s %s.%s on %s\n", a.Agent, a.Ref, a.Function, a.Server)
		}
	}
	if len(r.Pools) > 0 {
		fmt.Fprintf(w, "\nscript pools\n")
		for _, p := range r.Pools {
			fmt.Fprintf(w, "  %s: %s\n", p.Name, strings.Join(p.Agents, ", "))
		}
	}
	if len(r.Endpoints) > 0 {
		fmt.Fprintf(w, "\nhttp endpoints (scripts read them with the key of the installation)\n")
		for _, e := range r.Endpoints {
			fmt.Fprintf(w, "  %s  %s %s  key %s  agents %s\n", e.Name, e.Origin, strings.Join(e.Prefixes, " "), e.Secret, strings.Join(e.Agents, ", "))
		}
	}
	if len(r.Systems) > 0 {
		fmt.Fprintf(w, "\nsystems (owners connect their agents with keys of their own)\n")
		for _, s := range r.Systems {
			fmt.Fprintf(w, "  %s  organizations %s\n", s.Name, strings.Join(s.Orgs, ", "))
			for _, l := range []struct {
				label string
				fns   []string
			}{{"read", s.Reads}, {"change", s.Changes}, {"change without asking, when the owner says so", s.Auto}, {"closed", s.Closed}} {
				if len(l.fns) > 0 {
					fmt.Fprintf(w, "    %s: %s\n", l.label, strings.Join(l.fns, ", "))
				}
			}
			if s.AllTools {
				fmt.Fprintf(w, "    and every other function its server shows: reading as the server marks it, each change after a person\n")
			}
		}
	}
	if len(r.Unreferenced) > 0 {
		fmt.Fprintf(w, "\nunreferenced bindings (the platform team removes them with --unbind)\n  %s\n", strings.Join(r.Unreferenced, "\n  "))
	}
	if len(r.TwoRefs) > 0 {
		fmt.Fprintf(w, "\n%s\n", strings.Join(r.TwoRefs, "\n"))
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintf(w, "\nwarnings\n  %s\n", strings.Join(r.Warnings, "\n  "))
	}
}

func orNone(s string) string {
	if s == "" {
		return "no server"
	}
	return s
}

// PrintError prints a refusal of an apply: the code and every problem on a line.
func PrintError(w io.Writer, e *Error) {
	fmt.Fprintf(w, "%s: %s\n", e.Code, e.Msg)
	for _, p := range e.Problems {
		if p.Path == "" {
			fmt.Fprintf(w, "  %s\n", p.Msg)
		} else {
			fmt.Fprintf(w, "  %s: %s\n", p.Path, p.Msg)
		}
	}
	if removed, ok := e.Extra["removed"]; ok {
		fmt.Fprintf(w, "  would remove: %v\n", removed)
	}
	if acc, ok := e.Extra["access_removed"]; ok {
		fmt.Fprintf(w, "  access removed: %v\n", acc)
	}
}
