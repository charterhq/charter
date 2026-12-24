package replica_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/migrations"
)

func TestCore(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	c := &replica.Core{ID: "one", Version: "1.0.0", Schema: migrations.Last(), Pool: pool, Log: slog.New(slog.DiscardHandler)}
	c.Count(func() int { return 2 })
	run, stop := context.WithCancel(ctx)
	c.Keep(run)
	list := func() []replica.View {
		t.Helper()
		l, err := replica.List(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for range 100 {
		if len(list()) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	l := list()
	if len(l) != 1 || l[0].State != "running" || l[0].Running != 2 || l[0].Schema < 71 || l[0].Lost || l[0].DrainUntil != nil || c.Why() != "" {
		t.Fatalf("cores %+v, why %q", l, c.Why())
	}
	c.Drain(ctx, time.Now().Add(time.Hour))
	for i := 0; i < 100 && list()[0].State != "draining"; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if l = list(); l[0].State != "draining" || l[0].DrainUntil == nil || c.Why() != replica.Draining {
		t.Fatalf("cores %+v, why %q", l, c.Why())
	}
	if _, err := pool.Exec(ctx, `UPDATE core_replicas SET seen_at = now() - interval '61 seconds'`); err != nil {
		t.Fatal(err)
	}
	if l = list(); !l[0].Lost {
		t.Fatalf("a silent core is there: %+v", l)
	}
	stop()
	c.Leave()
	if l = list(); len(l) != 0 {
		t.Fatalf("cores after the end %+v", l)
	}
}

// A core judges others only after its own beats came for a minute without a gap; it leaves alone a core that does
// not say it lets go of a step, and its row stays while the queue has a job of it.
func TestLostCores(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	c := &replica.Core{ID: "one", Version: "1.0.0", Schema: migrations.Last(), Pool: pool, Log: slog.New(slog.DiscardHandler)}
	run, stop := context.WithCancel(ctx)
	c.Keep(run)
	at := time.Now()
	for s := 0; s <= 50; s += 10 {
		replica.Beaten(c, at.Add(time.Duration(s)*time.Second))
	}
	if replica.Steady(c, at.Add(59*time.Second)) || !replica.Steady(c, at.Add(61*time.Second)) {
		t.Error("a minute of beats makes a judge, less does not")
	}
	if replica.Steady(c, at.Add(80*time.Second)) {
		t.Error("a core with no beat for half a minute judges")
	}
	replica.Beaten(c, at.Add(90*time.Second)) // awake after a gap
	if replica.Steady(c, at.Add(100*time.Second)) {
		t.Error("a core that has just woken up judges")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO core_replicas (id, host, version, schema, seen_at, hands_over) VALUES
		('gone', 'h', '1', 76, now() - interval '61 seconds', true), ('earlier release', 'h', '0', 75, now() - interval '1 hour', false),
		('there', 'h', '1', 76, now() - interval '50 seconds', true)`); err != nil {
		t.Fatal(err)
	}
	if lost, err := c.Lost(ctx); err != nil || len(lost) != 1 || lost[0] != "gone" {
		t.Fatalf("lost %v: %v", lost, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, state, attempt, max_attempts, attempted_at, attempted_by) VALUES ('k', '{}', 'running', 1, 5, now(), '{zero,one}')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if l, err := replica.List(ctx, pool); err != nil || i > 200 {
			t.Fatalf("the core is not in the table: %v", err)
		} else if slices.ContainsFunc(l, func(v replica.View) bool { return v.ID == "one" }) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	left := func() (n int) {
		t.Helper()
		c.Leave()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM core_replicas WHERE id = 'one'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if left() != 1 {
		t.Fatal("a core that left a job behind is forgotten")
	}
	if _, err := pool.Exec(ctx, `UPDATE river_job SET state = 'completed', finalized_at = now()`); err != nil {
		t.Fatal(err)
	}
	if left() != 0 {
		t.Fatal("a core without work stays")
	}
}

// A beat its own pool cannot write goes by the pool of the steps.
func TestSpareBeat(t *testing.T) {
	pool, own := testdb.New(t), testdb.New(t)
	own.Close()
	ctx, stop := context.WithCancel(tenant.Background())
	c := &replica.Core{ID: "one", Version: "1.0.0", Schema: migrations.Last(), Pool: own, Spare: pool, Log: slog.New(slog.DiscardHandler)}
	c.Keep(ctx)
	defer stop()
	for i := 0; ; i++ {
		if l, err := replica.List(ctx, pool); err != nil || i > 200 {
			t.Fatalf("no beat: %v", err)
		} else if len(l) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGate(t *testing.T) {
	var g replica.Gate
	get := func(path string) int {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code
	}
	if h, r, api := get("/healthz"), get("/readyz"), get("/v1/me"); h != 200 || r != 503 || api != 503 {
		t.Fatalf("while it starts: health %d, ready %d, api %d", h, r, api)
	}
	g.Open(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	if code := get("/readyz"); code != http.StatusTeapot {
		t.Fatalf("open: %d", code)
	}
}
