package scripts_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/scripts"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

type journal struct {
	mu  sync.Mutex
	evs []tools.Event
}

func (j *journal) ToolEvent(_ context.Context, ev tools.Event) error {
	j.mu.Lock()
	j.evs = append(j.evs, ev)
	j.mu.Unlock()
	return nil
}

func (j *journal) kinds() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []string
	for _, e := range j.evs {
		out = append(out, e.Kind)
	}
	return out
}

// The model loop of a run: the guard offers script.<name> to an agent of a pool, checks the arguments,
// queues the call, a runner of another replica runs it, the result comes back; outside the pool the
// function is not there; a script of the package's own files does not run in a version a model wrote.
func TestGuardRunsScripts(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	testdb.Agent(t, pool, agentA, uuid.Nil)
	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	file := "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: test}\nscripts:\n  pools:\n    - {name: qa, agents: [" + agentA + "]}\n"
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{},
		integration.Env{Store: store}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := scripts.New(pool, settings(), live.Snapshot, nil)
	sctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	svc.Start(sctx)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	g := tools.New(tools.Config{Live: live, Store: store, Masker: mask, Scripts: svc})
	j := &journal{}
	g.SetEvents(j)
	runFake(t, "ws"+strings.TrimPrefix(srv.URL, "http")+runnerproto.Path, tokQA, []string{"python3"}, echo)
	waitRunner(t, svc, 1)

	f := fn("wordcount", "python3")
	f.Description = "Counts words"
	f.InputSchema = json.RawMessage(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`)
	s := driver.ToolScope{RunID: uuid.NewString(), Agent: agentA, Scenario: "count", Declared: []string{"script.*"}, Via: driver.ViaLoop,
		Version: "1.0.0", Functions: []driver.ScriptFunction{f}}

	list, err := g.List(ctx, s)
	if err != nil || len(list.Defs) != 1 || list.Defs[0].Name != "script.wordcount" || list.Defs[0].Description != "Counts words" {
		t.Fatalf("list: %+v %v", list, err)
	}
	out, err := g.Call(ctx, s, "script.wordcount", json.RawMessage(`{"text":"one two"}`))
	if err != nil || !strings.Contains(string(out), "one two") {
		t.Fatalf("call: %s %v", out, err)
	}
	if k := j.kinds(); len(k) != 1 || k[0] != tools.EventScriptCall {
		t.Fatalf("events: %v", k)
	}
	// arguments against the schema: the model learns why, nothing is queued
	var te *driver.ToolError
	if _, err := g.Call(ctx, s, "script.wordcount", json.RawMessage(`{"words":1}`)); !errors.As(err, &te) || !strings.Contains(te.Text, "schema") {
		t.Fatalf("bad arguments: %v", err)
	}
	// an agent of no pool sees nothing and calls nothing
	other := s
	other.Agent = agentNone
	if list, _ := g.List(ctx, other); len(list.Defs) != 0 {
		t.Fatalf("an agent of no pool sees %v", list.Defs)
	}
	if _, err := g.Call(ctx, other, "script.wordcount", json.RawMessage(`{"text":"x"}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("an agent of no pool called: %v", err)
	}
	// undeclared
	undeclared := s
	undeclared.Declared = []string{"jira.get_issue"}
	if _, err := g.Call(ctx, undeclared, "script.wordcount", json.RawMessage(`{"text":"x"}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("undeclared: %v", err)
	}
	// a version a model wrote does not run the package's own scripts
	own := f
	own.FromPackage, own.FromObject = true, true
	written := s
	written.Functions = []driver.ScriptFunction{own}
	if list, _ := g.List(ctx, written); len(list.Defs) != 0 {
		t.Fatalf("a version from an object offers its own script: %v", list.Defs)
	}
	if _, err := g.Call(ctx, written, "script.wordcount", json.RawMessage(`{"text":"x"}`)); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("a version from an object ran its own script: %v", err)
	}
	// a function reading an endpoint the registry does not have is not offered and does not run
	reads := f
	reads.Endpoints = []string{"wiki"}
	closed := s
	closed.Functions = []driver.ScriptFunction{reads}
	if list, _ := g.List(ctx, closed); len(list.Defs) != 0 {
		t.Fatalf("a function with an unknown endpoint is offered: %v", list.Defs)
	}
	var de *tools.DeniedError
	if _, err := g.Call(ctx, closed, "script.wordcount", json.RawMessage(`{"text":"x"}`)); !errors.As(err, &de) || de.Reason != tools.ReasonEndpointUnknown {
		t.Fatalf("a function with an unknown endpoint ran: %v", err)
	}
	// an action is no way to a script
	action := s
	action.Via = driver.ViaAction
	if err := g.Check(ctx, action, "script.wordcount"); !errors.Is(err, driver.ErrDenied) {
		t.Fatalf("a script as an action: %v", err)
	}
}
