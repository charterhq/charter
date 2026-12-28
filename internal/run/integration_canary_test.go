package run_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// canaryTrials counts the canaries the jobs of the engine run.
type canaryTrials struct {
	mu   sync.Mutex
	runs []string
}

func (c *canaryTrials) Trial(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func (c *canaryTrials) Read(context.Context, string, uuid.UUID, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func (c *canaryTrials) Samples(context.Context, []run.PublishFile, run.Publication) ([]run.PublishIntegration, error) {
	return nil, nil
}

func (c *canaryTrials) Canary(_ context.Context, agent, integration string) error {
	c.mu.Lock()
	c.runs = append(c.runs, agent+"/"+integration)
	c.mu.Unlock()
	return nil
}

func (c *canaryTrials) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.runs)
}

// A publication people confirmed writes the baselines of its integrations with an access; the tick queues
// each due integration once – a second tick, as of another replica, finds nothing – and the job runs its
// canaries.
func TestCanaries(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	alice := people["alice"]
	for _, a := range []string{"one", "two"} {
		testdb.Agent(t, pool, a, alice)
		if _, err := pool.Exec(ctx, `INSERT INTO integration_accesses (agent, integration, owner_account, origin, auth, check_path, state, set_by)
			VALUES ($1, 'crm', $2, 'https://crm.example.com', '{}', '/me', 'ok', $2)`, a, alice); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ins := []run.PublishIntegration{
		{Name: "crm", Samples: []run.PublishSample{{Function: "list_deals", Shape: json.RawMessage(`{"type":"object"}`)}},
			Expect: map[string]json.RawMessage{"me": json.RawMessage(`{"type":"object"}`)}},
		{Name: "mail"}, // no access: no canary
	}
	for _, a := range []string{"one", "two"} {
		if err := run.KeepCanaries(ctx, tx, a, "1.0.0", ins); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var base string
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*), min(baseline::text) FROM integration_canaries`).Scan(&n, &base); err != nil {
		t.Fatal(err)
	}
	if n != 2 || base != `{"me": {"expect": {"type": "object"}}, "list_deals": {"shape": {"type": "object"}}}` {
		t.Fatalf("%d rows, baseline %s", n, base)
	}

	// a broken integration starts over with a new version, and the replicas learn it
	if _, err := pool.Exec(ctx, `UPDATE integration_canaries SET fails = 3, broken = true, next_at = now() + interval '1 hour' WHERE agent = 'one'`); err != nil {
		t.Fatal(err)
	}
	var gen, gen2 int64
	_ = pool.QueryRow(ctx, `SELECT generation FROM integrations_state`).Scan(&gen)
	tx, _ = pool.Begin(ctx)
	if err := run.KeepCanaries(ctx, tx, "one", "1.1.0", ins); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit(ctx)
	var broken bool
	var version string
	_ = pool.QueryRow(ctx, `SELECT c.broken, c.version, s.generation FROM integration_canaries c, integrations_state s WHERE c.agent = 'one'`).Scan(&broken, &version, &gen2)
	if broken || version != "1.1.0" || gen2 != gen+1 {
		t.Fatalf("new version: broken %v version %s generation %d→%d", broken, version, gen, gen2)
	}

	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	if n, err := eng.CanaryTick(ctx); err != nil || n != 0 {
		t.Fatalf("without trials: %d %v", n, err)
	}
	trials := &canaryTrials{}
	eng.SetTrials(trials)
	if n, err := eng.CanaryTick(ctx); err != nil || n != 2 {
		t.Fatalf("first tick: %d %v", n, err)
	}
	if n, err := eng.CanaryTick(ctx); err != nil || n != 0 {
		t.Fatalf("second tick: %d %v", n, err)
	}
	waitFor(t, "the canaries run", func() bool { return trials.count() == 2 })
	time.Sleep(200 * time.Millisecond)
	if trials.count() != 2 {
		t.Fatalf("runs %v", trials.runs)
	}
}

func (*canaryTrials) Ready(context.Context, []run.PublishFile, run.Publication) error { return nil }

func (*canaryTrials) System(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
