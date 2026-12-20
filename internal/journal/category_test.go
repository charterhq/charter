package journal_test

import (
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

func categories(t *testing.T, s *stand, opt journal.Options) map[string]string {
	t.Helper()
	// a fresh reader: the list of stuck runs is cached for 2s
	f, err := journal.New(s.pool, opt).For(everything).Feed(tenant.Background(), journal.FeedRequest{Filter: filter(t, "period=7d"), Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range f.Runs {
		out[r.ID] = r.Category
	}
	return out
}

func TestCategories(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	opt := journal.Options{RescueAfter: 10 * time.Minute}
	ok := s.add(run{})
	failed := s.add(run{Status: "invalid"})
	conv := s.add(run{Trigger: "message"})
	convFailed := s.add(run{Trigger: "message", Status: "failed"})
	running := s.add(run{State: "model", StateChangedAgo: time.Minute})
	quiet := s.add(run{State: "model", StateChangedAgo: 20 * time.Minute})    // no job: stuck
	queued := s.add(run{State: "model", StateChangedAgo: 20 * time.Minute})   // its job waits in the queue
	overdue := s.add(run{State: "approving", StateChangedAgo: 2 * time.Hour}) // deadline 61s ago: stuck
	inSlack := s.add(run{State: "approving", StateChangedAgo: 2 * time.Hour}) // deadline 30s ago: within the slack
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state) VALUES
		(gen_random_uuid(), $1, 'approval', now() - interval '61 s', 'cancel', 'open'),
		(gen_random_uuid(), $2, 'approval', now() - interval '30 s', 'cancel', 'open')`, overdue, inSlack); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO river_job (args, kind, max_attempts, queue, state, priority)
		VALUES (jsonb_build_object('run_id', $1::text), 'charter_run_step', 5, 'default', 'available', 1)`, queued); err != nil {
		t.Fatal(err)
	}
	got := categories(t, s, opt)
	want := map[string]string{ok: "undeclared", failed: "failed", conv: "conversation", convFailed: "failed", running: "running",
		quiet: "stuck", queued: "running", overdue: "stuck", inSlack: "running"}
	for id, c := range want {
		if got[id] != c {
			t.Errorf("run %s: %q, want %q", id[len(id)-2:], got[id], c)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%d runs in the feed, want %d", len(got), len(want))
	}
	// the job is taken and lost: the run is stuck now
	if _, err := s.pool.Exec(ctx, `DELETE FROM river_job`); err != nil {
		t.Fatal(err)
	}
	if c := categories(t, s, opt)[queued]; c != "stuck" {
		t.Fatalf("run without its job: %q", c)
	}
	// every run is in one category: the counts of the categories add up to the window
	facets, err := journal.New(s.pool, opt).For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=7d"), Fields: []string{"category"}})
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, v := range facets.Fields["category"].Values {
		sum += v.Count
	}
	if sum != int64(len(want)) {
		t.Fatalf("categories count %d runs of %d", sum, len(want))
	}
}
