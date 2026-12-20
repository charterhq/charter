package clickhouse_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/clickhouse"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// With the ClickHouse journal a finished run goes from journal_outbox to charter_runs and its row of
// the outbox is marked shipped, as before the Postgres-only journal of spec 003. Needs Postgres
// (CHARTER_TEST_DATABASE_URL) and ClickHouse (CHARTER_TEST_CLICKHOUSE_URL).
func TestShipsFromOutbox(t *testing.T) {
	base := os.Getenv("CHARTER_TEST_CLICKHOUSE_URL")
	if base == "" {
		t.Skip("CHARTER_TEST_CLICKHOUSE_URL is not set")
	}
	pool := testdb.New(t)
	ctx := tenant.Background()
	scn := run.Scenario{Name: "triage", Level: 1, ModelClass: "c", Autonomy: "advise", OutputSchema: json.RawMessage(`{"type":"object"}`)}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": scn}})
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "alert-triage", Team: "sre"}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	ch := clickhouse.New(clickhouse.Config{URL: base, User: "charter", Password: "charter", Database: "default"})
	if err := ch.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	drv.Journal = ch
	eng, err := run.New(pool, drv, run.Config{FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond,
		ScheduleInterval: -1, ShipInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", run.Envelope{DeliveryID: "ship-" + time.Now().Format("150405.000"),
		Trigger: run.Trigger{Type: "event", Source: "alerts"}, Connection: "sre", Initiator: run.Initiator{Kind: "system", ID: "test"},
		Payload: json.RawMessage(`{"alertname":"DiskFull"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var shipped *time.Time
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && shipped == nil; time.Sleep(100 * time.Millisecond) {
		_ = pool.QueryRow(ctx, `SELECT shipped_at FROM journal_outbox WHERE run_id = $1`, id).Scan(&shipped)
	}
	if shipped == nil {
		t.Fatal("the record of the run is not shipped")
	}
	q := url.Values{"query": {"SELECT status, JSONExtractString(record, 'gen_ai.agent.name') FROM charter_runs_v2 WHERE run_id = '" + id + "' FORMAT TSV"},
		"user": {"charter"}, "password": {"charter"}}
	resp, err := http.Get(base + "/?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(b)) != "ok\talert-triage" {
		t.Fatalf("row in ClickHouse: %q", b)
	}
}
