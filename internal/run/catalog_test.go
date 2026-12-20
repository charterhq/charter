package run_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The catalog names what the installation can run and the agents published here, never addresses or
// settings; a model reads it as knowledge, templates read it as .catalog.
func TestCatalog(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	drv, _, _, _ := stub.Set(&stub.Model{})
	cfg := testConfig()
	cfg.Catalog = run.CatalogBase{Receivers: []string{"alertmanager"}, ModelClasses: []string{"fast"}, Channels: []string{"chat"}}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, err := eng.Catalog(tenant.Background(), access.ForPlatform(uuid.Nil))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	s := string(b)
	for _, want := range []string{`"alertmanager"`, `"fast"`, `"chat"`, `"alert-triage"`, `"message:requests"`, `"launch_types":["event","schedule","message","call","object"]`} {
		if !strings.Contains(s, want) {
			t.Fatalf("no %s in %s", want, s)
		}
	}
	for _, never := range []string{"http", "CHARTER_", "token", "@transition"} {
		if strings.Contains(s, never) {
			t.Fatalf("the catalog shows %s: %s", never, s)
		}
	}

	// an owner sees the agents of the service account and their own, never someone else's
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	bob := testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	for name, owner := range map[string]uuid.UUID{"a-demo": alice, "b-demo": bob} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: name, Team: "t", OwnerID: owner}, "1.0.0", "s", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	for scope, want := range map[string][]string{
		"bob":      {"alert-triage", "b-demo"},
		"platform": {"a-demo", "alert-triage", "b-demo"},
		"service":  {"alert-triage"},
	} {
		sc := map[string]access.Scope{"bob": access.ForAccount(bob), "platform": access.ForPlatform(uuid.Nil), "service": access.ForService("hook")}[scope]
		c, err := eng.Catalog(ctx, sc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.AgentNames, want) {
			t.Fatalf("the catalog of %s names %v", scope, c.AgentNames)
		}
	}
}

// A scenario over the object waits for its checks: the snapshot shows what keeps it, the command is
// refused with not_ready; a person's edit after a run makes that scenario stale for the templates.
func TestObjectRunChecks(t *testing.T) {
	pool := newDB(t)
	p := builderPackage()
	review := intake
	review.Name, review.Triggers = "review", []run.Trigger{{Type: "object", Source: "review"}}
	review.Object = &run.ScenarioObject{Label: "Review", Reads: []string{"work"}}
	p.Scenarios["review"] = review
	build := intake
	build.Name, build.Triggers = "build", []run.Trigger{{Type: "object", Source: "review"}}
	build.Object = &run.ScenarioObject{Label: "Build", Writes: []string{"notes"}}
	p.Scenarios["build"] = build
	p.Object.Actions = []run.ObjectAction{{Scenario: "review", Label: "Review", Reads: []string{"work"}},
		{Scenario: "build", Label: "Build", Writes: []string{"notes"}, Checks: `{{if not .state.work}}no work yet{{end}}
{{if not .ran.review}}review first{{else if .stale.review}}review again{{end}}
{{if not (has .catalog.launch_types "object")}}no object launches{{end}}`}}
	conn := p.Connections["platform"]
	conn.Scenarios = []string{"intake", "review", "build"}
	p.Connections["platform"] = conn
	applyPackage(t, pool, "1.0.0", p)
	model := &stub.Model{Outputs: []string{`{"reply":"looks fine"}`, `{"reply":"looks fine"}`, `{"reply":"built"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "draft", nil, as("alice"))

	problems := func() []string {
		v, err := eng.GetObject(ctx, obj.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range v.Actions {
			if a.Scenario == "build" {
				return a.Problems
			}
		}
		t.Fatal("no build action")
		return nil
	}
	if ps := problems(); strings.Join(ps, "|") != "no work yet|review first" {
		t.Fatalf("problems %q", ps)
	}
	var notReady *run.NotReadyError
	if _, err := eng.StartObjectRun(ctx, obj.ID, "build", 0, as("alice")); !errors.As(err, &notReady) {
		t.Fatalf("a scenario that is not ready: %v", err)
	}
	v, _ := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"triage"`), Rev: 0}}, "alice")
	id, err := eng.StartObjectRun(ctx, obj.ID, "review", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	if ps := problems(); len(ps) != 0 {
		t.Fatalf("ready to build: %q", ps)
	}
	v, _ = eng.GetObject(ctx, obj.ID)
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"work": {Value: json.RawMessage(`"triage alerts"`), Rev: v.Rev}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if ps := problems(); strings.Join(ps, "|") != "review again" {
		t.Fatalf("after a person's edit: %q", ps)
	}

	// a person answering what a scenario wrote does not make it stale: build writes notes, reads everything
	v, _ = eng.GetObject(ctx, obj.ID)
	id, err = eng.StartObjectRun(ctx, obj.ID, "review", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	v, _ = eng.GetObject(ctx, obj.ID)
	id, err = eng.StartObjectRun(ctx, obj.ID, "build", v.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	v, _ = eng.GetObject(ctx, obj.ID)
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"notes": {Value: json.RawMessage(`"answered"`), Rev: v.Rev}}, "alice"); err != nil {
		t.Fatal(err)
	}
	v, _ = eng.GetObject(ctx, obj.ID)
	for _, a := range v.Actions {
		if a.Scenario == "build" && (a.Ran == 0 || a.Stale) {
			t.Fatalf("build after a person answered its notes: %+v", a)
		}
	}
}
