package run_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// The list of objects narrows to one stage (spec 012, FR-004, T028), and on 10 thousand objects of an
// agent it answers within 50 ms at p95 without an index of its own.
func TestObjectsByStage(t *testing.T) {
	pool := newDB(t)
	ctx := tenant.Background()
	p, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}},
		Object: &run.ObjectSpec{Stages: []run.Stage{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}}})
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "o-demo", Team: "t"}, "1.0.0", "sha", p); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by, stage, updated_at)
		SELECT gen_random_uuid(), 'o-demo', 'c', 'k' || i, v.id, 'test', (ARRAY['a','b','c','d','e'])[1 + i % 5], now() - make_interval(secs => i)
		FROM agent_versions v, generate_series(1, 10000) i WHERE v.agent = 'o-demo'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE objects`); err != nil {
		t.Fatal(err)
	}
	drv, _, _, _ := stub.Set(&stub.Model{})
	eng, err := run.New(pool, drv, run.Config{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := eng.ListObjects(ctx, run.ObjectFilter{Agent: "o-demo", Stage: "c", Limit: 200})
	if err != nil || len(list) != 200 {
		t.Fatalf("stage c: %d %v", len(list), err)
	}
	for _, o := range list {
		if o.Stage != "c" {
			t.Fatalf("an object of stage %s in the list of c", o.Stage)
		}
	}
	var ms []float64
	for range 60 {
		t0 := time.Now()
		if _, err := eng.ListObjects(ctx, run.ObjectFilter{Agent: "o-demo", Stage: "d"}); err != nil {
			t.Fatal(err)
		}
		ms = append(ms, float64(time.Since(t0).Microseconds())/1000)
	}
	slices.Sort(ms)
	p95 := ms[len(ms)*95/100]
	t.Logf("p95 of ?stage= on 10k objects: %.1f ms", p95)
	if p95 > 50 {
		t.Errorf("p95 %.1f ms past 50 ms: an index on objects (agent, stage) is due (T028)", p95)
	}
}
