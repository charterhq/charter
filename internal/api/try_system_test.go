package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
	"github.com/charterhq/charter/internal/trial"
)

const triedCRM = `title: CRM
auth: {fields: [{name: key, secret: true}], headers: [{name: X-Api-Key, value: "{key}"}]}
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /me}}
  deals: {title: The latest deals, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /deals, query: {limit: "50"}}, answer: {deals: {path: "$.items[*]", fields: {id: {path: "$.id"}, amount: {path: "$.amount"}}}}}
  deal: {title: One deal, effect: read, input_schema: {type: object, required: [id], properties: {id: {type: string}}}, request: {method: GET, path: "/deals/{id}"}, answer: {stage: {path: "$.stage"}}}
  close: {title: Close a deal, effect: change, target: id, input_schema: {type: object, required: [id], properties: {id: {type: string}}}, request: {method: POST, path: "/deals/{id}/close"}}
canaries:
  - {function: deals, sample: true}
  - {function: deal, from: {id: {function: deals, path: "$.deals[0].id"}}}
`

// The person who gave a key learns at once whether the system answers as the draft says, and which scenario mends the
// description. They see their own records before they publish; without a key, an agreement or a canary there is nothing
// to show, and the draft is not published.
func TestTryAndPublishSystem(t *testing.T) {
	e, id := connectEnvWith(t, nil, &stub.Model{})
	ctx := tenant.Background()
	var changes atomic.Int32
	list := `{"items":[{"id":"D-1","amount":7},{"id":"D-2","amount":null},{"id":"D-3","amount":1},{"id":"D-4","amount":2}]}`
	crm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			changes.Add(1)
		}
		switch {
		case r.Header.Get("X-Api-Key") != annaKey:
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/me":
			_, _ = io.WriteString(w, `{"id":"anna"}`)
		case r.URL.Path == "/deals":
			_, _ = io.WriteString(w, list)
		case r.URL.Path == "/deals/D-1":
			_, _ = io.WriteString(w, `{"stage":"won"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer crm.Close()
	*e.direct = func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
		return connector.New(y, crm.URL, h, crm.Client())
	}
	e.systems.Resolver = testResolver(t, map[string]string{"crm.example.com": "93.184.216.34"})
	if _, err := e.pool.Exec(ctx, `UPDATE integrations_state SET owners = '{"enabled":true,"changes":true}', generation = generation + 1`); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// the builder has a scenario that writes descriptions of systems
	var stored json.RawMessage
	if err := e.pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE agent = 'builder'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var b run.Package
	if err := json.Unmarshal(stored, &b); err != nil {
		t.Fatal(err)
	}
	b.Object.Schema = strings.Replace(b.Object.Schema, `"work":`, `"notes":{"type":"array","x-charter-collection":true,"x-charter-check":"systems","items":{"type":"object","properties":{"id":{"type":"string"},"path":{"type":"string"},"content":{"type":"string"}}}},"work":`, 1)
	b.Object.Actions = append(b.Object.Actions, run.ObjectAction{Scenario: "describe-system", Label: "Describe the system", Writes: []string{"notes"}})
	b.Scenarios["describe-system"] = run.Scenario{Name: "describe-system", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object", OutputSchema: json.RawMessage(`{"type":"object"}`),
		Object: &run.ScenarioObject{Writes: []string{"notes"}}}
	stored, _ = json.Marshal(b)
	if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "builder", Team: "platform"}, "1.1.0", "sha2", stored); err != nil {
		t.Fatal(err)
	}
	e.s.Engine.SetTrials(&trial.Runner{Drafts: e.s.Engine, Systems: e.guard, Live: e.live.Snapshot})

	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	write := func(crmFile string) {
		t.Helper()
		read := func(p, old, new string) string {
			c, err := os.ReadFile("../../examples/ticket-triage/" + p)
			if err != nil || !strings.Contains(string(c), old) {
				t.Fatalf("%s: %v", p, err)
			}
			return strings.Replace(string(c), old, new, 1)
		}
		agent := read("agent.yml", "  tools: []\n", "  tools:\n    - {ref: crm, functions: [deals]}\n")
		i := strings.Index(agent, "  version: ")
		agent = agent[:i] + "  version: 9.0.0" + agent[i+strings.Index(agent[i:], "\n"):]
		scn := read("scenarios/classify/scenario.yml", "  level: 1\n", "  level: 2\n  tools: [crm.deals]\n")
		items, _ := json.Marshal([]map[string]string{{"id": "a", "path": "agent.yml", "content": agent}, {"id": "s", "path": "scenarios/classify/scenario.yml", "content": scn},
			{"id": "c", "path": "systems/crm.yml", "content": crmFile}})
		o, err := e.s.Engine.GetObject(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.Engine.EditState(ctx, id, map[string]run.FieldEdit{"package": {Value: items, Rev: o.Rev}}, "alice"); err != nil {
			t.Fatalf("the draft: %v", err)
		}
	}
	publish := func() error {
		o, err := e.s.Engine.GetObject(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.s.Engine.StartTransition(ctx, id, "published", o.Rev, by)
		return err
	}
	refused := func(when, code string) {
		t.Helper()
		var pe *run.PublishError
		if err := publish(); !asPublish(err, &pe) || pe.Code != code {
			t.Errorf("%s: %v, want %s", when, err, code)
		}
	}
	card := "ticket-triage/systems/crm"
	type tried struct {
		State string
		Calls []struct {
			Function, Outcome, Of string
			Missing               []string
			Records               *int
		}
		Fix *struct{ Scenario, Label string }
	}
	try := func(who string, want int) tried {
		t.Helper()
		code, _, raw := e.do(t, "POST", card+"/try?object="+id, who, nil)
		if code != want {
			t.Fatalf("try by %s: %d %s", who, code, raw)
		}
		if strings.Contains(raw, annaKey) || strings.Contains(raw, "D-1") {
			t.Errorf("the answer of a trial shows a value: %s", raw)
		}
		var out tried
		_ = json.Unmarshal([]byte(raw), &out)
		return out
	}

	write(strings.Split(triedCRM, "canaries:")[0])
	refused("no canary", "no_canary")
	write(triedCRM)
	refused("no key", "access_missing")
	if got := try("alice", 200); got.State != "access_missing" || len(got.Calls) != 0 {
		t.Errorf("without a key: %+v", got)
	}
	code, v, raw := e.do(t, "PUT", card+"?object="+id, "alice", map[string]any{"address": "https://crm.example.com", "fields": map[string]string{"key": annaKey}})
	if code != 200 || v.of("deal") != "needs_consent:" || v.of("deals") != "needs_consent:" || v.of("close") != "" {
		t.Fatalf("the canaries are agreed to as well, what the agent does not ask for is not: %d %s", code, raw)
	}
	refused("no agreement", "needs_consent")
	if code, _, raw := e.do(t, "POST", card+"/consent?object="+id, "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"deals": map[string]any{}, "deal": map[string]any{}}}); code != 200 {
		t.Fatalf("the word: %d %s", code, raw)
	}
	try("bob", 404)
	got := try("alice", 200)
	if got.State != "ok" || len(got.Calls) != 2 || got.Calls[0].Outcome != "ok" || *got.Calls[0].Records != 4 || got.Calls[1].Outcome != "ok" || got.Fix == nil || got.Fix.Scenario != "describe-system" {
		t.Fatalf("a system as described: %+v", got)
	}

	list = `{"items":[{"id":"D-1"}]}`
	if got := try("alice", 200); !slices.Equal(got.Calls[0].Missing, []string{"deals.amount"}) {
		t.Errorf("a field is gone: %+v", got)
	}
	list = `{"items":[]}`
	if got := try("alice", 200); got.Calls[1].Outcome != "untried" || got.Calls[1].Of != "deals" || *got.Calls[0].Records != 0 {
		t.Errorf("nothing to take an id from: %+v", got)
	}

	// without its list there is nothing to read: nobody is asked to confirm that
	list = `{"rows":[{"id":"D-1"}]}`
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	soon(t, "the refusal", func() bool {
		return strings.Contains(e.one(t, `SELECT coalesce(string_agg(error, ' '), '') FROM runs WHERE status = 'failed' AND state = 'done'`), "the system does not give deals")
	})
	if o, err := e.s.Engine.GetObject(ctx, id); err != nil || len(o.Waits) != 0 || o.Stage != "request" {
		t.Fatalf("published without a list: %+v %v", o.Waits, err)
	}

	// a field the system leaves out is told of in the confirmation, and its records are shown
	list = `{"items":[{"id":"D-1"},{"id":"D & 2"},{"id":"D-3"},{"id":"D-4"}]}`
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	var s *run.PublishSummary
	soon(t, "the confirmation", func() bool {
		o, err := e.s.Engine.GetObject(ctx, id)
		if err == nil && len(o.Waits) == 1 {
			s = o.Waits[0].Summary
		}
		return s != nil
	})
	if len(s.Integrations) != 1 || s.Integrations[0].Kind != "system" || s.Integrations[0].Domain != "example.com" || len(s.Integrations[0].Samples) != 1 {
		t.Fatalf("the system in the confirmation: %+v", s.Integrations)
	}
	sm := s.Integrations[0].Samples[0]
	if !strings.Contains(sm.Data, "D-3") || !strings.Contains(sm.Data, "D & 2") || strings.Contains(sm.Data, "D-4") || strings.Contains(sm.Data, "_charter") || !slices.Equal(sm.Missing, []string{"deals.amount"}) || *sm.Records != 4 {
		t.Errorf("the sample: %+v", sm)
	}
	if r := s.Integrations[0].Rights; len(r) != 1 || r[0].Path != "/deals?limit=50" || r[0].Host != "crm.example.com" {
		t.Errorf("rights: %+v", r)
	}
	if changes.Load() != 0 {
		t.Errorf("%d changes left", changes.Load())
	}
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE action = 'access.checked' AND details ->> 'tried' = 'true'`); n == "0" {
		t.Error("a trial is not in the audit")
	}
}

func asPublish(err error, pe **run.PublishError) bool {
	p, ok := err.(*run.PublishError)
	*pe = p
	return ok
}
