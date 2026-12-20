package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tenant"
)

// What people and models of an organization write stays in its journal (spec 022, FR-081): a canary in
// the event and in the answer of the model is in no line of the log of the core and in no span of the
// trace, on a run that ends well and on one whose answer fails its schema.
func TestContentNotInLogsAndTraces(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	const canary = "canary-7f3a9c-mail@example.com"
	var logs lockedBuffer
	mem := tracetest.NewInMemoryExporter()
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{
		fmt.Sprintf(`{"verdict":"noise","note":%q}`, canary),
		fmt.Sprintf(`{"no_verdict":%q}`, canary), fmt.Sprintf(`{"no_verdict":%q}`, canary), fmt.Sprintf(`{"no_verdict":%q}`, canary),
	}})
	cfg := testConfig()
	cfg.Telemetry = telemetry.NewWithExporter(mem)
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	for i := range 2 {
		env := envelope(fmt.Sprintf("d%d", i), "fp1")
		env.Payload = json.RawMessage(fmt.Sprintf(`{"alertname":"DiskFull","reporter":%q}`, canary))
		id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, id)
	}
	waitFor(t, "spans of both runs", func() bool { return len(mem.GetSpans()) >= 2 })
	if strings.Contains(logs.String(), canary) {
		t.Errorf("the log of the core holds the content of a run:\n%s", logs.String())
	}
	for _, s := range mem.GetSpans() {
		parts := []string{s.Name, s.Status.Description}
		for _, a := range s.Attributes {
			parts = append(parts, a.Value.Emit())
		}
		for _, e := range s.Events {
			parts = append(parts, e.Name)
			for _, a := range e.Attributes {
				parts = append(parts, a.Value.Emit())
			}
		}
		if strings.Contains(strings.Join(parts, " "), canary) {
			t.Errorf("span %s holds the content of a run", s.Name)
		}
	}
}
