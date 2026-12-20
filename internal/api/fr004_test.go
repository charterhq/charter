package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// failOnce fails its first call and answers after that.
type failOnce struct{ n atomic.Int32 }

func (m *failOnce) Run(context.Context, driver.StepRequest) (driver.StepResult, error) {
	if m.n.Add(1) == 1 {
		return driver.StepResult{Usage: driver.Usage{InputTokens: 3}}, errors.New("gateway down")
	}
	return driver.StepResult{Output: json.RawMessage(`{"verdict":"noise"}`), Usage: driver.Usage{InputTokens: 1}}, nil
}

type nowRetry struct{}

func (nowRetry) NextRetry(*rivertype.JobRow) time.Time { return time.Now() }

// FR-004: a run with a failed and repeated attempt of the model shows the same steps as before the
// journal – the literal is taken by the same scenario on the core before it.
func TestRunStepsAsBeforeTheJournal(t *testing.T) {
	pool := testdb.New(t)
	scn := run.Scenario{Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "advise",
		OutputSchema: json.RawMessage(`{"type":"object","required":["verdict"]}`)}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{scn.Name: scn}})
	if _, err := registry.Apply(tenant.Background(), pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	drv, _, _, _ := stub.Set(&stub.Model{})
	drv.Model = &failOnce{}
	eng, err := run.New(pool, drv, run.Config{FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond, RetryPolicy: nowRetry{}})
	if err != nil {
		t.Fatal(err)
	}
	s := &api.Server{Pool: pool, Engine: eng, Tokens: map[string]string{"cli-token": "lead"},
		Platform: map[string]bool{"lead": true}, Log: slog.Default()}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	e := env{srv: srv, pool: pool, s: s}

	ctx := tenant.Background()
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", run.Envelope{DeliveryID: "d1", Trigger: run.Trigger{Type: "event", Source: "alerts"},
		Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	// before the model stage usage has the seven keys, all zero
	_, doc := call(t, e, "GET", "/v1/runs/"+id, "cli-token", nil)
	if u, _ := json.Marshal(doc["usage"]); string(u) != `{"cached_tokens":0,"cost":0,"input_tokens":0,"output_tokens":0,"reasoning_tokens":0,"tool_calls":0,"tool_errors":0}` {
		t.Fatalf("usage before the model %s", u)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	waitStatus(t, e, id)
	_, doc = call(t, e, "GET", "/v1/runs/"+id, "cli-token", nil)
	var got []map[string]any
	for _, st := range doc["steps"].([]any) {
		m := st.(map[string]any)
		got = append(got, map[string]any{"state": m["state"], "attempt": m["attempt"], "outcome": m["outcome"]})
	}
	want := `[{"attempt":1,"outcome":"filtering","state":"accepted"},{"attempt":1,"outcome":"preparing","state":"filtering"},` +
		`{"attempt":1,"outcome":"model","state":"preparing"},{"attempt":2,"outcome":"validating","state":"model"},` +
		`{"attempt":1,"outcome":"checking","state":"validating"},{"attempt":1,"outcome":"responding","state":"checking"},` +
		`{"attempt":1,"outcome":"recording","state":"responding"},{"attempt":1,"outcome":"done","state":"recording"}]`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("steps\n got %s\nwant %s", b, want)
	}
	// usage counts the failed attempt too
	if u := doc["usage"].(map[string]any); u["input_tokens"] != 4.0 {
		t.Fatalf("usage %v", u)
	}
}
