package publish

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/charterhq/charter/internal/driver"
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
// object, so written by a model – a script of the package's own files.
func CheckFunctions(stored []byte, rules *ScriptRules, fromObject bool) error {
	fns := Functions(stored)
	if len(fns) == 0 {
		return nil
	}
	if rules == nil || !rules.Listen {
		return &run.PublishError{Code: "scripts_off", Msg: "the package has package scripts and this installation has no runner listener (CHARTER_RUNNER_LISTEN)"}
	}
	var problems []string
	for _, f := range fns {
		if fromObject && f.FromPackage {
			problems = append(problems, fmt.Sprintf("function %s: a package written in a conversation runs scripts of skill sources only, not its own files", f.Name))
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
		if fromObject {
			code = "script_from_object"
		}
		return &run.PublishError{Code: code, Msg: "the package scripts cannot run as declared", Problems: problems}
	}
	return nil
}

// FunctionSummaries are the package scripts of a publication as people confirm them.
func FunctionSummaries(stored []byte) []run.PublishFunction {
	out := []run.PublishFunction{}
	for _, f := range Functions(stored) {
		out = append(out, run.PublishFunction{Name: "script." + f.Name, Skill: f.Skill, Path: f.Path, Commit: f.Commit, Digest: f.Digest,
			Runtime: f.Runtime, Endpoints: append([]string{}, f.Endpoints...), OwnFiles: f.FromPackage,
			Note: "reads everything its endpoint keys allow under their prefixes, whoever starts the run"})
	}
	return out
}
