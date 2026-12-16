package publish_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
)

func stored(t *testing.T, fns ...driver.ScriptFunction) []byte {
	t.Helper()
	b, err := json.Marshal(pkg.Stored{Scenarios: map[string]run.Scenario{"count": {Name: "count", Functions: fns}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckFunctions(t *testing.T) {
	rules := &publish.ScriptRules{Listen: true, QueueWait: 30 * time.Second, StepTimeout: 10 * time.Minute,
		Max: driver.ScriptLimits{TimeoutMS: 600_000, CPUMS: 600_000, MemoryBytes: 1 << 30, OutputBytes: 4 << 20}}
	ok := driver.ScriptFunction{Name: "wordcount", Runtime: "python3", Limits: driver.ScriptLimits{TimeoutMS: 60_000}}
	if err := publish.CheckFunctions(stored(t, ok), rules, false); err != nil {
		t.Fatalf("a fitting function: %v", err)
	}
	if err := publish.CheckFunctions(stored(t), nil, false); err != nil {
		t.Fatalf("no functions, no listener: %v", err)
	}
	for _, tc := range []struct {
		name       string
		fn         driver.ScriptFunction
		rules      *publish.ScriptRules
		fromObject bool
		code, want string
	}{
		{"no listener", ok, &publish.ScriptRules{}, false, "scripts_off", "CHARTER_RUNNER_LISTEN"},
		{"above the ceiling", driver.ScriptFunction{Name: "big", Limits: driver.ScriptLimits{MemoryBytes: 2 << 30}}, rules, false, "invalid", "limits.memory"},
		{"no room in a step", driver.ScriptFunction{Name: "slow", Limits: driver.ScriptLimits{TimeoutMS: 590_000}}, rules, false, "invalid", "do not fit in a step"},
		{"own files from an object", driver.ScriptFunction{Name: "own", FromPackage: true, Limits: driver.ScriptLimits{TimeoutMS: 1000}}, rules, true, "script_from_object", "skill sources only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := publish.CheckFunctions(stored(t, tc.fn), tc.rules, tc.fromObject)
			var pe *run.PublishError
			if !errors.As(err, &pe) || pe.Code != tc.code || !strings.Contains(pe.Msg+strings.Join(pe.Problems, ";"), tc.want) {
				t.Fatalf("got %v, want %s %q", err, tc.code, tc.want)
			}
		})
	}
	// a script of a skill source is fine from an object
	src := ok
	src.Skill, src.Commit = "count", "abc"
	if err := publish.CheckFunctions(stored(t, src), rules, true); err != nil {
		t.Fatalf("a skill source script from an object: %v", err)
	}
	if s := publish.FunctionSummaries(stored(t, src), "qa", nil); len(s) != 1 || s[0].Name != "script.wordcount" || s[0].Commit != "abc" || s[0].OwnFiles ||
		!s[0].Visible || s[0].Note != "" {
		t.Fatalf("summary %+v", s)
	}
}

// The summary names what a script reads with the keys of the installation: origin, prefixes, methods and
// the secret; an endpoint the registry does not know, or one that does not let the agent in, hides the
// function and warns endpoint_unknown.
func TestFunctionEndpoints(t *testing.T) {
	snap := integration.NewSnapshot(integration.Snapshot{Endpoints: map[string]*integration.Endpoint{
		"wiki": {Name: "wiki", Origin: "https://wiki.example.com:443", Prefixes: []string{"/rest/api/"},
			Auth: integration.Auth{Type: "header", Secret: "wiki-token"}, Agents: []string{"qa"}},
	}})
	f := driver.ScriptFunction{Name: "trace", Runtime: "python3", Endpoints: []string{"wiki"}}
	s := publish.FunctionSummaries(stored(t, f), "qa", snap)
	if len(s) != 1 || !s[0].Visible || s[0].Note == "" || len(s[0].Endpoints) != 1 {
		t.Fatalf("summary: %+v", s)
	}
	if e := s[0].Endpoints[0]; e.Origin != "https://wiki.example.com:443" || e.Secret != "wiki-token" || strings.Join(e.Methods, ",") != "GET,HEAD" ||
		strings.Join(e.Prefixes, ",") != "/rest/api/" {
		t.Fatalf("endpoint: %+v", e)
	}
	if w := publish.FunctionWarnings(stored(t, f), "qa", snap); len(w) != 0 {
		t.Fatalf("warnings of a known endpoint: %v", w)
	}
	for agent, fn := range map[string]driver.ScriptFunction{
		"other": f, // the endpoint does not let the agent in
		"qa":    {Name: "trace", Runtime: "python3", Endpoints: []string{"nope"}},
	} {
		s := publish.FunctionSummaries(stored(t, fn), agent, snap)
		w := publish.FunctionWarnings(stored(t, fn), agent, snap)
		if s[0].Visible || s[0].Reason != "endpoint_unknown" || len(w) != 1 || !strings.Contains(w[0], "endpoint_unknown") {
			t.Fatalf("%s %v: summary %+v warnings %v", agent, fn.Endpoints, s, w)
		}
	}
}
