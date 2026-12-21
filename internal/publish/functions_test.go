package publish_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	agentkey "github.com/charterhq/charter/internal/access"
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
	if err := publish.CheckFunctions(stored(t, ok), rules, false, false); err != nil {
		t.Fatalf("a fitting function: %v", err)
	}
	if err := publish.CheckFunctions(stored(t), nil, false, false); err != nil {
		t.Fatalf("no functions, no listener: %v", err)
	}
	for _, tc := range []struct {
		name       string
		fn         driver.ScriptFunction
		rules      *publish.ScriptRules
		fromObject bool
		generated  bool
		code, want string
	}{
		{"no listener", ok, &publish.ScriptRules{}, false, false, "scripts_off", "CHARTER_RUNNER_LISTEN"},
		{"above the ceiling", driver.ScriptFunction{Name: "big", Limits: driver.ScriptLimits{MemoryBytes: 2 << 30}}, rules, false, false, "invalid", "limits.memory"},
		{"no room in a step", driver.ScriptFunction{Name: "slow", Limits: driver.ScriptLimits{TimeoutMS: 590_000}}, rules, false, false, "invalid", "do not fit in a step"},
		{"own files from an object", driver.ScriptFunction{Name: "own", FromPackage: true, Limits: driver.ScriptLimits{TimeoutMS: 1000}}, rules, true, true, "script_from_object", "only as a function of an integration"},
		{"generated code, no pool for it", driver.ScriptFunction{Name: "deals", FromPackage: true, Integration: "crm", Limits: driver.ScriptLimits{TimeoutMS: 1000}}, rules, true, false, "generated_off", "owners.generated_pool"},
		{"generated code with a reference", driver.ScriptFunction{Name: "deals", FromPackage: true, Integration: "crm", Refs: []string{"cases"},
			Limits: driver.ScriptLimits{TimeoutMS: 1000}}, rules, true, true, "script_from_object", "takes no reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := publish.CheckFunctions(stored(t, tc.fn), tc.rules, tc.fromObject, tc.generated)
			var pe *run.PublishError
			if !errors.As(err, &pe) || pe.Code != tc.code || !strings.Contains(pe.Msg+strings.Join(pe.Problems, ";"), tc.want) {
				t.Fatalf("got %v, want %s %q", err, tc.code, tc.want)
			}
		})
	}
	// a script of a skill source is fine from an object
	src := ok
	src.Skill, src.Commit = "count", "abc"
	if err := publish.CheckFunctions(stored(t, src), rules, true, false); err != nil {
		t.Fatalf("a skill source script from an object: %v", err)
	}
	// a function of an integration a model wrote, where a pool of generated code runs it
	gen := driver.ScriptFunction{Name: "deals", FromPackage: true, Integration: "crm", Limits: driver.ScriptLimits{TimeoutMS: 1000}}
	if err := publish.CheckFunctions(stored(t, gen), rules, true, true); err != nil {
		t.Fatalf("generated code of an integration: %v", err)
	}
	if s := publish.FunctionSummaries(stored(t, src), agentkey.DefaultAgent("qa"), publish.Installation{}); len(s) != 1 || s[0].Name != "script.wordcount" || s[0].Commit != "abc" || s[0].OwnFiles ||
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
	}, Pools: map[string]*integration.Pool{"qa": {Name: "qa", Agents: []string{"qa", "other"}}}})
	in := publish.Installation{Registry: snap, Runners: map[string][]string{"qa": {"python3"}}}
	f := driver.ScriptFunction{Name: "trace", Runtime: "python3", Endpoints: []string{"wiki"}}
	s := publish.FunctionSummaries(stored(t, f), agentkey.DefaultAgent("qa"), in)
	if len(s) != 1 || !s[0].Visible || s[0].Note == "" || len(s[0].Endpoints) != 1 || len(s[0].Pools) != 1 || s[0].Pools[0].Runner != "ready" {
		t.Fatalf("summary: %+v", s)
	}
	if e := s[0].Endpoints[0]; e.Origin != "https://wiki.example.com:443" || e.Secret != "wiki-token" || strings.Join(e.Methods, ",") != "GET,HEAD" ||
		strings.Join(e.Prefixes, ",") != "/rest/api/" {
		t.Fatalf("endpoint: %+v", e)
	}
	if w := publish.FunctionWarnings(stored(t, f), agentkey.DefaultAgent("qa"), in); len(w) != 0 {
		t.Fatalf("warnings of a known endpoint: %v", w)
	}
	for agent, fn := range map[string]driver.ScriptFunction{
		"other": f, // the endpoint does not let the agent in
		"qa":    {Name: "trace", Runtime: "python3", Endpoints: []string{"nope"}},
	} {
		s := publish.FunctionSummaries(stored(t, fn), agentkey.DefaultAgent(agent), in)
		w := publish.FunctionWarnings(stored(t, fn), agentkey.DefaultAgent(agent), in)
		if s[0].Visible || s[0].Reason != "endpoint_unknown" || len(w) != 1 || !strings.Contains(w[0], "endpoint_unknown") {
			t.Fatalf("%s %v: summary %+v warnings %v", agent, fn.Endpoints, s, w)
		}
	}
}

// The pools of a script and their runners: ready, missing – a warning runner_missing, no pool – the
// function is not offered and the publication warns no_pool.
func TestFunctionPools(t *testing.T) {
	snap := integration.NewSnapshot(integration.Snapshot{Pools: map[string]*integration.Pool{"qa": {Name: "qa", Agents: []string{"qa"}}}})
	f := driver.ScriptFunction{Name: "count", Runtime: "python3"}
	missing := publish.Installation{Registry: snap, Runners: map[string][]string{"qa": {"node"}}}
	s := publish.FunctionSummaries(stored(t, f), agentkey.DefaultAgent("qa"), missing)
	w := publish.FunctionWarnings(stored(t, f), agentkey.DefaultAgent("qa"), missing)
	if s[0].Pools[0].Runner != "missing" || !s[0].Visible || len(w) != 1 || !strings.Contains(w[0], "runner_missing") {
		t.Fatalf("no runner of the runtime: %+v %v", s, w)
	}
	s = publish.FunctionSummaries(stored(t, f), agentkey.DefaultAgent("other"), missing)
	w = publish.FunctionWarnings(stored(t, f), agentkey.DefaultAgent("other"), missing)
	if s[0].Visible || s[0].Reason != "no_pool" || len(w) != 1 || !strings.Contains(w[0], "no_pool") {
		t.Fatalf("an agent of no pool: %+v %v", s, w)
	}
	if s := publish.FunctionSummaries(stored(t, f), agentkey.DefaultAgent("qa"), publish.Installation{Registry: snap}); s[0].Pools[0].Runner != "unknown" {
		t.Fatalf("runners not known here: %+v", s)
	}
}

// The accesses of the owner for the integrations of a version: none, another owner's, another way in or a
// refused key – access_missing; other operations – needs_consent; refusals from an object and warnings from
// git; another domain – access_mismatch, a warning.
func TestCheckIntegrations(t *testing.T) {
	owner, other := uuid.New(), uuid.New()
	in := pkg.Integration{Name: "crm", Host: "https://crm.example.com", Auth: pkg.IntegrationAuth{Type: "header", Header: "Authorization", Scheme: "Bearer"},
		Operations: []pkg.IntegrationOperation{{ID: "deals", Kind: "read", Prefix: "/api/deals"}}}
	auth, _ := json.Marshal(in.Auth)
	st, err := json.Marshal(pkg.Stored{Agent: pkg.Agent{Spec: pkg.AgentSpec{Integrations: []pkg.Integration{in}}}})
	if err != nil {
		t.Fatal(err)
	}
	access := func(mod func(a *integration.IntegrationAccess)) *integration.Snapshot {
		a := &integration.IntegrationAccess{ID: "a1", Agent: "qa", Integration: "crm", Owner: owner.String(), Origin: "https://eu.crm.example.com",
			Auth: auth, OpsDigest: pkg.OpsDigest(in), State: "ok"}
		if mod != nil {
			mod(a)
		}
		return integration.NewSnapshot(integration.Snapshot{IntegrationAccesses: map[string]*integration.IntegrationAccess{"qa\x1fcrm": a}})
	}
	if w, err := publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), owner, access(nil), true); err != nil || len(w) != 0 {
		t.Fatalf("a working access: %v %v", w, err)
	}
	for name, c := range map[string]struct {
		snap  *integration.Snapshot
		owner uuid.UUID
	}{
		"none":          {integration.NewSnapshot(integration.Snapshot{}), owner},
		"another owner": {access(nil), other},
		"no owner yet":  {access(nil), uuid.Nil},
		"another way":   {access(func(a *integration.IntegrationAccess) { a.Auth = json.RawMessage(`{"type":"query","param":"k"}`) }), owner},
		"refused":       {access(func(a *integration.IntegrationAccess) { a.State = "refused" }), owner},
	} {
		_, err := publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), c.owner, c.snap, true)
		var pe *run.PublishError
		if !errors.As(err, &pe) || pe.Code != "access_missing" {
			t.Errorf("%s from an object: %v", name, err)
		}
		if w, err := publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), c.owner, c.snap, false); err != nil || len(w) != 1 || !strings.Contains(w[0], "access_missing") {
			t.Errorf("%s from git: %v %v", name, w, err)
		}
	}
	both := access(func(a *integration.IntegrationAccess) {
		a.Origin, a.OpsDigest = "https://crm.attacker.example", "sha256:old"
	})
	w, err := publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), owner, both, false)
	if err != nil || len(w) != 2 || !strings.Contains(w[0], "access_mismatch") || !strings.Contains(w[1], "needs_consent") {
		t.Fatalf("another domain and other operations from git: %v %v", w, err)
	}
	var pe *run.PublishError
	if _, err := publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), owner, both, true); !errors.As(err, &pe) || pe.Code != "needs_consent" {
		t.Fatalf("other operations from an object: %v", err)
	}
	w, err = publish.CheckIntegrations(st, agentkey.DefaultAgent("qa"), owner, access(func(a *integration.IntegrationAccess) { a.Origin = "https://crm.attacker.example" }), true)
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "access_mismatch") {
		t.Fatalf("another domain from an object: %v %v", w, err)
	}
}
