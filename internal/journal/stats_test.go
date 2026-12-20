package journal_test

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
)

// set changes a run of the stand: its duration, wait, cost and tokens.
func (s *stand) set(id string, dur, wait time.Duration, cost float64, unknown bool) {
	s.t.Helper()
	if _, err := s.pool.Exec(tenant.Background(), `
		UPDATE runs SET finished_at = CASE WHEN state = 'done' THEN started_at + $2::interval END, wait_ms = $3,
		       cost = $4, cost_unknown = $5, tokens_in = 100, tokens_out = 10
		WHERE id = $1::uuid`, id, dur.String(), wait.Milliseconds(), cost, unknown); err != nil {
		s.t.Fatal(err)
	}
}

func TestStats(t *testing.T) {
	s := newStand(t, journal.Options{})
	j := journal.New(s.pool, journal.Options{RescueAfter: 10 * time.Minute, RetentionDays: 90})
	ctx := tenant.Background()

	// the window: the last 24 hours
	s.set(s.add(run{}), 10*time.Second, 0, 0.01, false)
	s.set(s.add(run{Ago: 2 * time.Hour}), 20*time.Second, 5*time.Second, 0.02, false) // 15 s without the approval
	s.set(s.add(run{Status: "failed", Ago: 3 * time.Hour}), 4*time.Second, 0, 0.005, false)
	s.set(s.add(run{Status: "skipped", Ago: 4 * time.Hour}), time.Second, 0, 0, false)
	s.set(s.add(run{Status: "ok", Ago: 5 * time.Hour}), 30*time.Second, 0, 0.03, true)
	s.set(s.add(run{State: "working", Ago: 6 * time.Hour, StateChangedAgo: 2 * time.Hour}), 0, 0, 0, false) // stuck
	// the window before: a stuck one and an ok one
	s.set(s.add(run{Ago: 30 * time.Hour}), time.Second, 0, 0.001, false)
	s.set(s.add(run{State: "working", Ago: 31 * time.Hour, StateChangedAgo: 2 * time.Hour}), 0, 0, 0, false)
	// older than both windows
	s.set(s.add(run{Ago: 60 * time.Hour}), time.Second, 0, 1, false)

	st, err := j.For(everything).Stats(ctx, filter(t, "period=24h"))
	if err != nil {
		t.Fatal(err)
	}
	w, p := st.Window, st.Previous
	if w.Runs != 6 || w.Finished != 4 || w.OK != 3 || w.CostUnknownRuns != 1 || w.Stuck != 1 || w.TokensIn != 600 || w.TokensOut != 60 {
		t.Fatalf("window %+v", w)
	}
	if math.Abs(w.Cost-0.065) > 1e-9 {
		t.Fatalf("cost %v", w.Cost)
	}
	// durations 4, 10, 15, 30 s: p50 12.5 s, p95 15 + 0.85 × 15 s
	if math.Abs(w.P50MS-12500) > 1 || math.Abs(w.P95MS-27750) > 1 {
		t.Fatalf("p50 %v p95 %v", w.P50MS, w.P95MS)
	}
	if p.Runs != 2 || p.Finished != 1 || p.OK != 1 || p.Stuck != 1 || math.Abs(p.Cost-0.001) > 1e-9 {
		t.Fatalf("previous %+v", p)
	}
	if st.RetentionDays != 90 || st.AsOf.IsZero() {
		t.Fatalf("retention %d, as of %v", st.RetentionDays, st.AsOf)
	}
	// the counts agree with the database
	var runs, finished int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'done' AND status NOT IN ('skipped', 'suspended'))
		FROM runs WHERE received_at >= now() - interval '24 hours'`).Scan(&runs, &finished); err != nil || runs != w.Runs || finished != w.Finished {
		t.Fatalf("database %d %d, stats %d %d, %v", runs, finished, w.Runs, w.Finished, err)
	}

	// filters hold for both windows
	if st, err = j.For(everything).Stats(ctx, filter(t, "period=24h&status=failed")); err != nil || st.Window.Runs != 1 || st.Previous.Runs != 0 {
		t.Fatalf("filtered %+v %v", st, err)
	}
}

func TestHistogram(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	s.add(run{Ago: 3 * time.Hour})
	s.add(run{Status: "failed", Ago: 3 * time.Hour})
	s.add(run{Agent: "beta", State: "working", Ago: 50 * time.Hour})

	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	h, err := s.j.For(everything).Histogram(ctx, journal.HistogramRequest{Filter: filter(t, "period=30d&tz=Asia/Tokyo"), Group: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if h.Bucket != 86400 || len(h.Buckets) < 30 || len(h.Buckets) > 31 {
		t.Fatalf("30 days: bucket %d, %d columns", h.Bucket, len(h.Buckets))
	}
	total := map[string]int64{}
	for _, b := range h.Buckets {
		lt := b.T.In(tokyo)
		if lt.Hour() != 0 || lt.Minute() != 0 {
			t.Fatalf("a column starts at %v, not at the local midnight", lt)
		}
		if b.By == nil {
			t.Fatal("an empty column has no map")
		}
		for k, n := range b.By {
			total[k] += n
		}
	}
	if total["ok"] != 1 || total["failed"] != 1 || total["running"] != 1 {
		t.Fatalf("by status %v", total)
	}

	// 24 hours: 10 minutes, the runs of 3 hours ago in one column
	h, err = s.j.For(everything).Histogram(ctx, journal.HistogramRequest{Filter: filter(t, "period=24h"), Group: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if h.Bucket != 600 || len(h.Buckets) < 144 || len(h.Buckets) > 145 {
		t.Fatalf("24 hours: bucket %d, %d columns", h.Bucket, len(h.Buckets))
	}
	n := 0
	for _, b := range h.Buckets {
		if b.By["alpha"] > 0 {
			n++
			if b.By["alpha"] != 2 || time.Since(b.T) < 3*time.Hour || time.Since(b.T) > 3*time.Hour+10*time.Minute {
				t.Fatalf("column %v %v", b.T, b.By)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d columns with alpha", n)
	}

	// over 5000 columns
	req, err := journal.ParseHistogram(filter(t, "period=24h"), "", "1")
	if err != nil {
		t.Fatal(err)
	}
	var br *journal.BadRequest
	if _, err = s.j.For(everything).Histogram(ctx, req); !errors.As(err, &br) || br.Code != "too_many_buckets" {
		t.Fatalf("too many: %v", err)
	}
	if _, err = journal.ParseHistogram(filter(t, "period=24h"), "polarity", ""); !errors.As(err, &br) {
		t.Fatalf("bad group: %v", err)
	}
}

// Over 10 agents the histogram names the top 10 and puts the rest in other.
func TestHistogramTopAgents(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	for i := 1; i <= 12; i++ {
		name := fmt.Sprintf("a%02d", i)
		if _, err := registry.Apply(ctx, s.pool, registry.Agent{Name: name, Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < i; k++ {
			s.add(run{Agent: name})
		}
	}
	h, err := s.j.For(everything).Histogram(ctx, journal.HistogramRequest{Filter: filter(t, "period=24h"), Group: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	total := map[string]int64{}
	for _, b := range h.Buckets {
		for k, n := range b.By {
			total[k] += n
		}
	}
	if len(total) != 11 || total["other"] != 3 || total["a12"] != 12 || total["a01"] != 0 {
		t.Fatalf("top agents %v", total)
	}
}
