package publish

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
)

// ScriptRules are what an installation allows of package scripts (contracts/config.md of spec 014).
type ScriptRules struct {
	// Listen: the installation has a listener of runners; without it a package with scripts is refused.
	Listen bool
	// Max are the ceilings of the limits of a call.
	Max driver.ScriptLimits
	// QueueWait plus the timeout of a script stays under StepTimeout: a call must fit in a step.
	QueueWait, StepTimeout time.Duration
}

// Functions are the package scripts of a compiled package, by name.
func Functions(stored []byte) []driver.ScriptFunction {
	var st pkg.Stored
	if json.Unmarshal(stored, &st) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []driver.ScriptFunction
	names := make([]string, 0, len(st.Scenarios))
	for n := range st.Scenarios {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, f := range st.Scenarios[n].Functions {
			if !seen[f.Name] {
				seen[f.Name] = true
				out = append(out, f)
			}
		}
	}
	return out
}

// CheckFunctions refuses a package whose scripts the installation cannot run as declared: no listener
// of runners, a limit above a ceiling, a call that does not fit in a step, or – published from an
// object, so written by a model – a script of the package's own files: allowed only for a function of an
// integration and only where a pool of generated code runs it (generated).
func CheckFunctions(stored []byte, rules *ScriptRules, generated bool) error {
	fns := Functions(stored)
	if len(fns) == 0 {
		return nil
	}
	if rules == nil || !rules.Listen {
		return &run.PublishError{Code: "scripts_off", Msg: "the package has package scripts and this installation has no runner listener (CHARTER_RUNNER_LISTEN)"}
	}
	var problems []string
	off, refused := 0, false
	for _, f := range fns {
		switch {
		case !f.Generated():
		case f.Integration == "":
			refused = true
			problems = append(problems, fmt.Sprintf("function %s: a package written in a conversation runs its own files only as a function of an integration", f.Name))
		case !generated:
			off++
			problems = append(problems, fmt.Sprintf("function %s: this installation does not run code a model wrote (owners.generated_pool)", f.Name))
		}
		if f.Generated() && len(f.Refs) > 0 {
			// what a run read would reach code a model wrote, and its requests could carry it out
			refused = true
			problems = append(problems, fmt.Sprintf("function %s: code a model wrote takes no reference (x-charter-ref)", f.Name))
		}
		for _, l := range []struct {
			name       string
			v, ceiling int64
		}{
			{"timeout", f.Limits.TimeoutMS, rules.Max.TimeoutMS}, {"cpu", f.Limits.CPUMS, rules.Max.CPUMS},
			{"memory", f.Limits.MemoryBytes, rules.Max.MemoryBytes}, {"output", f.Limits.OutputBytes, rules.Max.OutputBytes},
		} {
			if l.ceiling > 0 && l.v > l.ceiling {
				problems = append(problems, fmt.Sprintf("function %s: limits.%s is above the ceiling of the installation (%d)", f.Name, l.name, l.ceiling))
			}
		}
		timeout := time.Duration(f.Limits.TimeoutMS) * time.Millisecond
		if timeout == 0 {
			timeout = time.Duration(rules.Max.TimeoutMS) * time.Millisecond / 10 // the default is checked where it is set
		}
		if rules.StepTimeout > 0 && timeout+rules.QueueWait >= rules.StepTimeout {
			problems = append(problems, fmt.Sprintf("function %s: its timeout and the wait for a runner (%s) do not fit in a step (%s)", f.Name, rules.QueueWait, rules.StepTimeout))
		}
	}
	if len(problems) > 0 {
		code := "invalid"
		switch {
		case off == len(problems):
			code = "generated_off"
		case refused:
			code = "script_from_object"
		}
		return &run.PublishError{Code: code, Msg: "the package scripts cannot run as declared", Problems: problems}
	}
	return nil
}

// Installation is what a summary of scripts reads of the installation: the registry of integrations and
// the runners connected now.
type Installation struct {
	Registry *integration.Snapshot
	// Runners are the runtimes of the runners connected now, by pool; nil – not known on this replica.
	Runners map[string][]string
}

// runner says whether a pool has a connected runner with the runtime: ready, missing, or unknown.
func (in Installation) runner(pool, runtime string) string {
	if in.Runners == nil {
		return "unknown"
	}
	if slices.Contains(in.Runners[pool], runtime) {
		return "ready"
	}
	return "missing"
}

// FunctionSummaries are the package scripts of a publication as people confirm them: what code runs, on
// which pools and what it reads through the core with the keys of the installation.
func FunctionSummaries(stored []byte, key access.AgentKey, in Installation) []run.PublishFunction {
	snap := in.Registry
	out := []run.PublishFunction{}
	for _, f := range Functions(stored) {
		s := run.PublishFunction{Name: "script." + f.Name, Skill: f.Skill, Path: f.Path, Commit: f.Commit, Digest: f.Digest,
			Runtime: f.Runtime, Pools: []run.PublishPool{}, Endpoints: []run.PublishEndpoint{}, OwnFiles: f.FromPackage, Visible: true, Refs: f.Refs}
		for _, pool := range snap.PoolsOfFunction(key, f.Integration != "", f.Generated()) {
			s.Pools = append(s.Pools, run.PublishPool{Name: pool, Runner: in.runner(pool, f.Runtime)})
		}
		if snap != nil && len(s.Pools) == 0 {
			s.Visible, s.Reason = false, "no_pool"
		}
		for _, name := range f.Endpoints {
			pe := run.PublishEndpoint{Name: name, Prefixes: []string{}, Methods: []string{}}
			var e *integration.Endpoint
			if snap != nil {
				e = snap.Endpoints[name]
			}
			if e != nil {
				pe.Origin, pe.Prefixes, pe.Methods, pe.Secret = e.Origin, append(pe.Prefixes, e.Prefixes...), []string{"GET", "HEAD"}, e.Auth.Secret
			}
			if (e == nil || !e.Admits(key)) && s.Visible {
				s.Visible, s.Reason = false, "endpoint_unknown"
			}
			s.Endpoints = append(s.Endpoints, pe)
		}
		if len(f.Endpoints) > 0 {
			s.Note = "reads everything the keys of its endpoints allow under their prefixes, whoever starts the run"
		}
		out = append(out, s)
	}
	return out
}

// FunctionWarnings are what a publication should know of its scripts in this installation: no pool runs
// them or no runner of their runtime is connected, an endpoint is unknown or does not let the agent in.
// None stops a publication.
func FunctionWarnings(stored []byte, key access.AgentKey, in Installation) []string {
	agent := key.Name
	var out []string
	for _, f := range FunctionSummaries(stored, key, in) {
		if f.Reason == "no_pool" {
			out = append(out, fmt.Sprintf("%s: no pool of runners (scripts.pools) takes calls of %s (no_pool): the model is not offered the function", f.Name, agent))
		}
		var missing []string
		for _, p := range f.Pools {
			if p.Runner == "missing" {
				missing = append(missing, p.Name)
			}
		}
		if len(missing) > 0 && len(missing) == len(f.Pools) {
			out = append(out, fmt.Sprintf("%s: no runner with %s is connected in pools %s (runner_missing): calls fail until one connects",
				f.Name, f.Runtime, strings.Join(missing, ", ")))
		}
		for _, e := range f.Endpoints {
			if e.Origin == "" {
				out = append(out, fmt.Sprintf("%s: endpoint %s is not in http_endpoints (endpoint_unknown): the model is not offered the function", f.Name, e.Name))
			} else if in.Registry != nil && !in.Registry.Endpoints[e.Name].Admits(key) {
				out = append(out, fmt.Sprintf("%s: endpoint %s does not let %s in (endpoint_unknown): the model is not offered the function", f.Name, e.Name, agent))
			}
		}
	}
	return out
}

// CheckIntegrations says how the accesses of the owner stand for the integrations of a version. No access
// that works for it (none, another owner's, another way in, the key refused) – access_missing; operations
// other than the access agreed to – needs_consent. A version published from an object is refused for
// either, since its samples cannot be shown (the owner agrees in the form of the access, without the key);
// from git they are warnings. An address on another domain than the package names – access_mismatch, a
// warning.
func CheckIntegrations(stored []byte, key access.AgentKey, owner uuid.UUID, snap *integration.Snapshot, fromObject bool) ([]string, error) {
	var st pkg.Stored
	if json.Unmarshal(stored, &st) != nil {
		return nil, nil
	}
	for n := range st.Systems {
		if snap != nil && snap.Systems[n] != nil {
			// one name is one system: the agent would send the key of one to the other
			return nil, &run.PublishError{Code: "system_taken", Msg: "the installation has a system " + n + " already: use it, or name the one of the package otherwise"}
		}
	}
	var warnings, missing, consent []string
	for _, in := range st.Agent.Spec.Integrations {
		a := snap.IntegrationAccessOf(key, in.Name)
		auth, _ := json.Marshal(in.Auth)
		switch {
		case a == nil || owner == uuid.Nil || a.Owner != owner.String():
			missing = append(missing, fmt.Sprintf("%s: the owner of the agent has not entered the access (access_missing)", in.Name))
			continue
		case !integration.SameAuth(a.Auth, auth):
			missing = append(missing, fmt.Sprintf("%s: the access was entered for another way in (access_missing): the owner enters it again", in.Name))
			continue
		case a.State != "ok":
			missing = append(missing, fmt.Sprintf("%s: the system refused the key of the access (access_missing): the owner enters it again", in.Name))
			continue
		}
		if host := hostOf(in.Host); host != "" && accesses.Domain(host) != accesses.Domain(hostOf(a.Origin)) {
			warnings = append(warnings, fmt.Sprintf("%s: the access goes to %s, the package names %s (access_mismatch)",
				in.Name, accesses.Domain(hostOf(a.Origin)), accesses.Domain(host)))
		}
		if a.OpsDigest != pkg.OpsDigest(in) {
			consent = append(consent, fmt.Sprintf("%s: the version reads other paths than the owner agreed to (needs_consent)", in.Name))
		}
	}
	switch {
	case fromObject && len(missing) > 0:
		return nil, &run.PublishError{Code: "access_missing", Msg: "no samples of the integrations can be shown: the owner enters the accesses first", Problems: missing}
	case fromObject && len(consent) > 0:
		return nil, &run.PublishError{Code: "needs_consent", Msg: "the owner agrees to what the version reads first, in the form of the access", Problems: consent}
	}
	return slices.Concat(missing, warnings, consent), nil
}

// hostOf is the host of an address; "" – none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
