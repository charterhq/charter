package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// gatherEnv is an agent of alice that reads the projects of the tracker before its model and has no tools.
func gatherEnv(t *testing.T, function string) (systemEnv, *stub.Model) {
	t.Helper()
	model := &stub.Model{Outputs: []string{`{}`}}
	e := newSystemEnvWith(t, "    isolated_keys: true\n", run.ConnActive, model, func(b tools.Backend) tools.Backend { return b })
	p := run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 1, ModelClass: "c", Autonomy: "advise", Triggers: []run.Trigger{{Type: "event", Source: "tickets"}},
		Gather: []gather.Source{{ID: "projects", Function: function, Max: 10, Items: gather.Items{Path: "$[*]", Fields: map[string]integration.AnswerField{"id": {Path: "$.key"}}}}}}},
		Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort"}, Status: run.ConnShadow, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw"}}}}}
	b, _ := json.Marshal(p)
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "1.1.0", "sha2", b); err != nil {
		t.Fatal(err)
	}
	return e, model
}

func (e systemEnv) gathers(t *testing.T, model *stub.Model) (status, text, input string) {
	t.Helper()
	before := model.CallCount()
	id, _, err := e.s.Engine.Accept(tenant.Background(), "sorter", "sort", run.Envelope{DeliveryID: uuid.NewString(), Connection: "main",
		Trigger: run.Trigger{Type: "event", Source: "tickets"}, Initiator: run.Initiator{Kind: "system", ID: "test"}, Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, id) == "done" })
	if model.CallCount() > before {
		input = string(model.InputAt(model.CallCount() - 1))
	}
	return e.one(t, `SELECT status FROM runs WHERE id = $1`, id), e.one(t, `SELECT error FROM runs WHERE id = $1`, id), input
}

// The owner agrees to what is gathered as to any read, in the same card. Their key reads, in shadow too, and taken back
// it reads no more: the run says why and the model is not asked.
func TestGatherByTheOwner(t *testing.T) {
	e, model := gatherEnv(t, "tracker.list_projects")
	const at = "sorter/systems/tracker"
	if s, text, in := e.gathers(t, model); s != run.StatusFailed || !strings.Contains(text, "gather projects: denied: nobody connected Tracker yet") || in != "" {
		t.Fatalf("with no key: %s %q", s, text)
	}
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 || v.of("list_projects") != "needs_consent:" {
		t.Fatalf("the card: %d %s", code, raw)
	}
	if s, text, _ := e.gathers(t, model); s != run.StatusFailed || !strings.Contains(text, "has not agreed to tracker.list_projects") {
		t.Fatalf("without the word of the owner: %s %q", s, text)
	}
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"list_projects": map[string]any{}}}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	s, text, in := e.gathers(t, model)
	if s != run.StatusOK || !strings.Contains(strings.ReplaceAll(in, " ", ""), `"items":[{"id":"OPS"},{"id":"OPS-1"}]`) || strings.Contains(in, "printer") {
		t.Fatalf("%s %q, the model got %s", s, text, in)
	}
	if got := model.Tools[len(model.Tools)-1]; len(got) != 0 {
		t.Errorf("the model has tools: %v", got)
	}
	// the breakdown of the rights shows it as a read of the agent
	if code, raw := rawCall(t, e.env, "GET", "/v1/integrations/access?agent=sorter", "alice", nil); code != 200 || !strings.Contains(raw, `"read":["tracker.list_projects"]`) {
		t.Errorf("rights: %d %s", code, raw)
	}
	if code, _, raw := e.do(t, "DELETE", at, "alice", nil); code != 204 {
		t.Fatalf("%d %s", code, raw)
	}
	if s, text, _ := e.gathers(t, model); s != run.StatusFailed || !strings.Contains(text, "was taken back") {
		t.Errorf("taken back: %s %q", s, text)
	}
}

// A function that changes something is never gathered, whatever the owner agreed to, and is refused when it is published.
func TestGatherOnlyReads(t *testing.T) {
	e, model := gatherEnv(t, "tracker.assign_issue")
	const at = "sorter/systems/tracker"
	_, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
	_, _, _ = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"assign_issue": map[string]any{"mode": "auto"}}})
	if s, text, in := e.gathers(t, model); s != run.StatusFailed || !strings.Contains(text, "gather projects: denied") || in != "" {
		t.Errorf("%s %q", s, text)
	}
	conn, err := e.pool.Acquire(tenant.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	check := func(function string) error {
		b, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Gather: []gather.Source{{ID: "a", Function: function}}}}})
		return checkActions(conn.Conn(), b, e.live.Snapshot())
	}
	var pe *run.PublishError
	if err := check("tracker.assign_issue"); !errors.As(err, &pe) || pe.Code != "invalid" || !strings.Contains(pe.Msg, "changes the system") {
		t.Errorf("published: %v", err)
	}
	for _, f := range []string{"tracker.list_projects", "unheard.of"} {
		if err := check(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	// a core of an earlier release would ask the model without the data
	if _, err := e.pool.Exec(tenant.Background(), `INSERT INTO core_replicas (id, host, version, schema, state, started_at, seen_at) VALUES ('old', 'h', '0.41.0', 95, 'running', now(), now())`); err != nil {
		t.Fatal(err)
	}
	if err := check("tracker.list_projects"); !errors.As(err, &pe) || pe.Code != "core_too_old" {
		t.Errorf("beside an earlier core: %v", err)
	}
}

func checkActions(conn *pgx.Conn, stored json.RawMessage, reg *integration.Snapshot) error {
	return publish.CheckActions(tenant.Background(), conn, stored, access.DefaultAgent("sorter"), reg, 0)
}

// What asking again may help with is told from what it may not, by the server itself and by the systems of owners alike.
func TestGatherKinds(t *testing.T) {
	e, _ := gatherEnv(t, "tracker.list_projects")
	const at = "sorter/systems/tracker"
	_, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
	_, _, _ = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"list_projects": map[string]any{}}})
	scope := driver.ToolScope{RunID: uuid.NewString(), Agent: "sorter", Owner: e.alice, Declared: []string{"tracker.list_projects"}, Shadow: true}
	read := func() (string, error) {
		out, err := e.guard.Gather(context.WithoutCancel(tenant.Background()), scope, "tracker.list_projects", json.RawMessage(`{}`))
		return string(out), err
	}
	if out, err := read(); err != nil || !strings.Contains(out, "OPS-1") {
		t.Fatalf("%s %v", out, err)
	}
	var ge *driver.GatherError
	for _, tc := range []struct{ mode, kind string }{{"off", driver.GatherUnavailable}, {"401", driver.GatherDenied}} {
		e.srv.SetMode(tc.mode)
		if _, err := read(); !errors.As(err, &ge) || ge.Kind != tc.kind || strings.Contains(ge.Text, "MARK") || strings.Contains(ge.Text, e.srv.URL) {
			t.Errorf("%s: %v", tc.mode, err)
		}
	}
	e.srv.SetMode("ok")
	other := scope
	other.Declared = nil
	if _, err := e.guard.Gather(tenant.Background(), other, "tracker.list_projects", nil); !errors.As(err, &ge) || ge.Kind != driver.GatherDenied {
		t.Errorf("not declared: %v", err)
	}
}
