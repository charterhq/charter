package replica_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	c := &replica.Core{ID: "one", Version: "1.0.0", Schema: migrations.Last(), Pool: pool, Log: slog.New(slog.DiscardHandler), Running: func() int { return 2 }}
	run, stop := context.WithCancel(ctx)
	go c.Run(run)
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
