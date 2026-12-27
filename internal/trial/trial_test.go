package trial_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
	"github.com/charterhq/charter/internal/trial"
)

// the package of a builder draft with an integration crm and its canary list_deals
const fixture = "../api/testdata/deal-digest"

type drafts struct{ d run.Draft }

func (d drafts) DraftPackage(context.Context, string) (run.Draft, error) { return d.d, nil }

// scripts answers each call with the next outcome and counts the calls.
type scripts struct {
	mu    sync.Mutex
	calls []string
	next  func(fn driver.ScriptFunction) tools.ScriptOutcome
}

func (s *scripts) Trial(_ context.Context, owner uuid.UUID, agent string, fn driver.ScriptFunction, _ json.RawMessage) (tools.ScriptOutcome, error) {
	s.mu.Lock()
	s.calls = append(s.calls, agent+"/"+fn.Name+"/"+owner.String())
	s.mu.Unlock()
	return s.next(fn), nil
}

func (s *scripts) Canary(_ context.Context, agent, version string, fn driver.ScriptFunction, _ json.RawMessage) (tools.ScriptOutcome, error) {
	s.mu.Lock()
	s.calls = append(s.calls, agent+"/"+fn.Name+"/canary@"+version)
	s.mu.Unlock()
	return s.next(fn), nil
}

func files(t *testing.T, fix func(path, content string) string) []run.PublishFile {
	t.Helper()
	var out []run.PublishFile
	err := fs.WalkDir(os.DirFS(fixture), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(fixture + "/" + p)
		if err != nil {
			return err
		}
		c := string(b)
		if fix != nil {
			c = fix(p, c)
		}
		out = append(out, run.PublishFile{Path: p, Content: c})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// digest is the ops digest of crm as the fixture has it.
func digest(t *testing.T) string {
	t.Helper()
	return pkg.OpsDigest(pkg.Integration{Operations: []pkg.IntegrationOperation{
		{ID: "deals", Kind: "read", Prefix: "/api/v2/deals", Label: "read deals"},
		{ID: "me", Kind: "read", Prefix: "/api/v2/me", Label: "who the key is"},
	}})
}

type setup struct {
	owner, creator uuid.UUID
	access         *integration.IntegrationAccess
	generated      bool
}

func runner(t *testing.T, s setup, sc *scripts, fix func(path, content string) string) *trial.Runner {
	t.Helper()
	snap := integration.Snapshot{IntegrationAccesses: map[string]*integration.IntegrationAccess{}, Pools: map[string]*integration.Pool{}}
	if s.generated {
		snap.Pools["generated"] = &integration.Pool{Name: "generated", AnyAgent: true, Generated: true}
		snap.Owners.GeneratedPool = "generated"
	}
	if s.access != nil {
		snap.IntegrationAccesses["deal-digest\x1fcrm"] = s.access
	}
	live := integration.NewSnapshot(snap)
	r := &trial.Runner{Drafts: drafts{run.Draft{Files: files(t, fix), Creator: s.creator}}, Live: func() *integration.Snapshot { return live },
		Calls: 5}
	if sc != nil {
		r.Scripts = sc
	}
	return r
}

func result(t *testing.T, r *trial.Runner, args string) trial.Result {
	t.Helper()
	b, err := r.Trial(tenant.Background(), uuid.NewString(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("trial: %v", err)
	}
	var out trial.Result
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func okAccess(owner uuid.UUID, d string) *integration.IntegrationAccess {
	return &integration.IntegrationAccess{ID: "a1", Agent: "deal-digest", Integration: "crm", Owner: owner.String(), Origin: "https://crm.example.com",
		Auth: json.RawMessage(`{"type":"header","header":"Authorization","scheme":"Bearer"}`), OpsDigest: d, State: "ok"}
}

// Nothing runs unless the installation has a pool of generated code and the creator of the object entered
// an access that agrees to the operations of the draft and works.
func TestTrialConditions(t *testing.T) {
	owner := uuid.New()
	d := digest(t)
	never := &scripts{next: func(driver.ScriptFunction) tools.ScriptOutcome { t.Fatal("called"); return tools.ScriptOutcome{} }}
	for want, s := range map[string]setup{
		"generated_off":  {creator: owner, access: okAccess(owner, d)},
		"access_missing": {creator: owner, generated: true},
		"needs_consent":  {creator: owner, generated: true, access: okAccess(owner, "sha256:old")},
		"access_refused": {creator: owner, generated: true, access: func() *integration.IntegrationAccess { a := okAccess(owner, d); a.State = "refused"; return a }()},
	} {
		if got := result(t, runner(t, s, never, nil), `{}`); len(got.Integrations) != 1 || got.Integrations[0].State != want {
			t.Errorf("%s: %+v", want, got)
		}
	}
	// the access of someone else, or a draft without a creator
	for name, s := range map[string]setup{
		"another owner": {creator: uuid.New(), generated: true, access: okAccess(owner, d)},
		"no creator":    {generated: true, access: okAccess(owner, d)},
	} {
		if got := result(t, runner(t, s, never, nil), `{}`); got.Integrations[0].State != "access_missing" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := result(t, runner(t, setup{creator: owner, generated: true, access: okAccess(owner, d)}, nil, nil), `{}`); got.Integrations[0].State != "scripts_off" {
		t.Errorf("no runners: %+v", got)
	}
	var te *driver.ToolError
	if _, err := runner(t, setup{}, never, nil).Trial(tenant.Background(), "x", json.RawMessage(`{"integration":"nope"}`)); !errors.As(err, &te) {
		t.Errorf("an unknown integration: %v", err)
	}
}

// A call: the model learns the outcome, the statuses and the shape – never a value, an output or stderr.
func TestTrialOutcomes(t *testing.T) {
	owner := uuid.New()
	s := setup{creator: owner, generated: true, access: okAccess(owner, digest(t))}
	net := func(statuses ...int) tools.ScriptEvent {
		return tools.ScriptEvent{Kind: tools.EventScriptNet, Data: map[string]any{"endpoint": "crm", "statuses": statuses}}
	}
	for _, c := range []struct {
		out     tools.ScriptOutcome
		outcome string
	}{
		{tools.ScriptOutcome{Output: json.RawMessage(`{"items":[{"id":7,"title":"Secret deal","sum":12.5,"owner":{"email":"a@b.example"}}],"next":null}`),
			Events: []tools.ScriptEvent{net(200)}}, "ok"},
		{tools.ScriptOutcome{Output: json.RawMessage(`"Secret deal"`), Events: []tools.ScriptEvent{net(200)}}, "invalid_json"},
		{tools.ScriptOutcome{Failure: "exit", Text: "the script exited with code 1:\nTraceback: Secret deal", Events: []tools.ScriptEvent{net(500)}}, "http_5xx"},
		{tools.ScriptOutcome{Failure: "exit", Text: "the script exited with code 1:\nSecret deal"}, "exit_code"},
		{tools.ScriptOutcome{Output: json.RawMessage(`{}`), Events: []tools.ScriptEvent{{Kind: tools.EventScriptDenied, Data: map[string]any{"endpoint": "crm", "reason": "operation"}}}}, "denied_operation"},
		{tools.ScriptOutcome{Failure: "limit", Events: []tools.ScriptEvent{{Kind: tools.EventScriptLimit, Data: map[string]any{"limit": "timeout"}}}}, "timeout"},
		{tools.ScriptOutcome{Failure: "runner_missing"}, "no_runner"},
	} {
		sc := &scripts{next: func(driver.ScriptFunction) tools.ScriptOutcome { return c.out }}
		b, err := runner(t, s, sc, nil).Trial(tenant.Background(), "x", nil)
		if err != nil {
			t.Fatal(err)
		}
		var got trial.Result
		_ = json.Unmarshal(b, &got)
		call := got.Integrations[0].Calls[0]
		if call.Outcome != c.outcome || call.Function != "list_deals" {
			t.Errorf("%s: %+v", c.outcome, call)
		}
		if strings.Contains(string(b), "Secret") || strings.Contains(string(b), "a@b.example") || strings.Contains(string(b), "12.5") {
			t.Errorf("%s: a value reached the model: %s", c.outcome, b)
		}
		if sc.calls[0] != "deal-digest/list_deals/"+owner.String() {
			t.Errorf("called as %v", sc.calls)
		}
		if c.outcome == "ok" && !strings.Contains(string(call.Shape), `"title":{"type":"string"}`) {
			t.Errorf("shape %s", call.Shape)
		}
	}
}

// The same files and access give the same answer without calling again; other files call again; the calls
// of a trial are bounded.
func TestTrialCacheAndCalls(t *testing.T) {
	owner := uuid.New()
	s := setup{creator: owner, generated: true, access: okAccess(owner, digest(t))}
	sc := &scripts{next: func(driver.ScriptFunction) tools.ScriptOutcome {
		return tools.ScriptOutcome{Output: json.RawMessage(`[]`)}
	}}
	r := runner(t, s, sc, nil)
	if got := result(t, r, `{}`); got.Integrations[0].Cached {
		t.Fatalf("first: %+v", got)
	}
	if got := result(t, r, `{"integration":"crm"}`); !got.Integrations[0].Cached || len(sc.calls) != 1 {
		t.Fatalf("again: %+v, %d calls", got, len(sc.calls))
	}
	// the script changed: called again
	r.Drafts = runner(t, s, sc, func(p, c string) string {
		if strings.HasSuffix(p, ".py") {
			return c + "\n# changed\n"
		}
		return c
	}).Drafts
	if got := result(t, r, `{}`); got.Integrations[0].Cached || len(sc.calls) != 2 {
		t.Fatalf("a changed script was not tried: %d calls", len(sc.calls))
	}
	// three canaries, one call: two are skipped
	three := runner(t, s, sc, func(p, c string) string {
		if p == "agent.yml" {
			return strings.Replace(c, "- {function: list_deals, args: {limit: 3}, sample: true}",
				"- {function: list_deals, args: {limit: 3}, sample: true}\n        - {function: list_deals, args: {limit: 1}}\n        - {function: list_deals, args: {limit: 2}}", 1)
		}
		return c
	})
	three.Calls = 1
	if got := result(t, three, `{}`); got.Integrations[0].Skipped != 2 || len(got.Integrations[0].Calls) != 1 {
		t.Fatalf("bounded: %+v", got)
	}
}

func TestShapeHasNoValues(t *testing.T) {
	long := strings.Repeat("k", 65)
	got, ok := trial.Shape(json.RawMessage(`{"a":1,"b":1.5,"c":"x","d":true,"e":null,"f":[{"g":"y"},{"g":2}],"` + long + `":"z"}`))
	if !ok {
		t.Fatal("no shape")
	}
	s := string(got)
	for _, v := range []string{`"x"`, `"y"`, `"z"`, long, "1.5"} {
		if strings.Contains(s, v) {
			t.Fatalf("%s in %s", v, s)
		}
	}
	for _, want := range []string{`"a":{"type":"integer"}`, `"b":{"type":"number"}`, `"anyOf"`, `"x-charter-more-keys":true`} {
		if !strings.Contains(s, want) {
			t.Fatalf("%s not in %s", want, s)
		}
	}
}

// The card of a publication: rights built from the operations at the address the owner entered, who will see
// it, the first elements of the owner's data, masked and cut; a sample that does not come refuses it.
func TestSamples(t *testing.T) {
	owner := uuid.New()
	s := setup{creator: owner, generated: true, access: okAccess(owner, digest(t))}
	items := `[{"id":1,"title":"Deal one","token":"tok-SECRET-1"},{"id":2},{"id":3},{"id":4,"title":"Deal four"}]`
	sc := &scripts{next: func(driver.ScriptFunction) tools.ScriptOutcome {
		return tools.ScriptOutcome{Output: json.RawMessage(`{"items":` + items + `,"total":4}`)}
	}}
	r := runner(t, s, sc, nil)
	r.Mask = func(s string) string { return strings.ReplaceAll(s, "tok-SECRET-1", "***") }
	files := r.Drafts.(drafts).d.Files
	got, err := r.Samples(tenant.Background(), files, run.Publication{Owner: owner})
	if err != nil || len(got) != 1 {
		t.Fatalf("samples: %+v %v", got, err)
	}
	in := got[0]
	if in.Domain != "example.com" || in.Origin != "https://crm.example.com" || len(in.Rights) != 2 ||
		in.Rights[0].Text != "read crm.example.com/api/v2/deals and everything under it" || strings.Join(in.VisibleTo, ",") != "sales" {
		t.Fatalf("integration: %+v", in)
	}
	if len(in.Samples) != 1 || in.Samples[0].Function != "list_deals" || in.Samples[0].Cut ||
		!strings.Contains(in.Samples[0].Data, "Deal one") || strings.Contains(in.Samples[0].Data, "Deal four") ||
		strings.Contains(in.Samples[0].Data, "SECRET") || len(in.Samples[0].Shape) == 0 {
		t.Fatalf("sample: %+v", in.Samples)
	}
	// a long answer is cut
	sc.next = func(driver.ScriptFunction) tools.ScriptOutcome {
		return tools.ScriptOutcome{Output: json.RawMessage(`[{"text":"` + strings.Repeat("я", 3000) + `"}]`)}
	}
	if got, err := r.Samples(tenant.Background(), files, run.Publication{Owner: owner}); err != nil || !got[0].Samples[0].Cut || len(got[0].Samples[0].Data) > 2048 {
		t.Fatalf("cut: %v", err)
	}
	// a sample that does not come
	sc.next = func(driver.ScriptFunction) tools.ScriptOutcome {
		return tools.ScriptOutcome{Failure: "exit", Events: []tools.ScriptEvent{{Kind: tools.EventScriptNet, Data: map[string]any{"endpoint": "crm", "statuses": []int{503}}}}}
	}
	var pe *run.PublishError
	if _, err := r.Samples(tenant.Background(), files, run.Publication{Owner: owner}); !errors.As(err, &pe) || pe.Code != "trial_failed" || !strings.Contains(strings.Join(pe.Problems, ";"), "http_5xx") {
		t.Fatalf("failed sample: %v", err)
	}
	for code, s := range map[string]setup{
		"access_missing": {creator: owner, generated: true},
		"needs_consent":  {creator: owner, generated: true, access: okAccess(owner, "sha256:old")},
		"trial_failed":   {creator: owner, access: okAccess(owner, digest(t))},
	} {
		if _, err := runner(t, s, sc, nil).Samples(tenant.Background(), files, run.Publication{Owner: owner}); !errors.As(err, &pe) || pe.Code != code {
			t.Errorf("%s: %v", code, err)
		}
	}
}
