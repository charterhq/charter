package journal_test

import (
	"math"
	"testing"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
)

// steps writes n rows under run id: stages at the given seqs, every other row a tool call under the
// stage before it, cost 0.001 each; the rows at failed have status failed.
func (s *stand) steps(id string, n int, stages []int64, failed ...int64) {
	s.t.Helper()
	_, err := s.pool.Exec(tenant.Background(), `
		WITH st AS (SELECT unnest($3::bigint[]) AS seq)
		INSERT INTO run_steps (run_id, seq, state, attempt, outcome, started_at, finished_at, kind, parent_seq, status, cost)
		OVERRIDING SYSTEM VALUE
		SELECT $1::uuid, g, 'working', 1, 'done', now() - interval '1 hour', now() - interval '1 hour',
		       CASE WHEN g IN (SELECT seq FROM st) THEN 'stage' ELSE 'tool_call' END,
		       CASE WHEN g IN (SELECT seq FROM st) THEN NULL ELSE (SELECT max(seq) FROM st WHERE seq < g) END,
		       CASE WHEN g = ANY($4::bigint[]) THEN 'failed' ELSE 'ok' END,
		       CASE WHEN g IN (SELECT seq FROM st) THEN NULL ELSE 0.001 END
		FROM generate_series(1, $2::int) g`, id, n, stages, failed)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.pool.Exec(tenant.Background(), `UPDATE runs SET steps = $2 WHERE id = $1::uuid`, id, n); err != nil {
		s.t.Fatal(err)
	}
}

func TestDetailDisplayRule(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()

	small := s.add(run{})
	s.steps(small, 12, []int64{1, 7}, 3)
	d, err := s.j.For(everything).Detail(ctx, small, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.StepsTotal != 12 || d.StepsTruncated || len(d.Steps) != 12 {
		t.Fatalf("small run: total %d, truncated %v, shown %d", d.StepsTotal, d.StepsTruncated, len(d.Steps))
	}

	big := s.add(run{})
	s.steps(big, 6000, []int64{1, 3001}, 10)
	d, err = s.j.For(everything).Detail(ctx, big, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.StepsTotal != 6000 || !d.StepsTruncated {
		t.Fatalf("big run: total %d, truncated %v", d.StepsTotal, d.StepsTruncated)
	}
	want := []int64{1, 10, 3001}
	for q := int64(5001); q <= 6000; q++ {
		want = append(want, q)
	}
	if len(d.Steps) != len(want) {
		t.Fatalf("big run shows %d steps, want %d", len(d.Steps), len(want))
	}
	for i, st := range d.Steps {
		if st.Seq != want[i] {
			t.Fatalf("step %d is seq %d, want %d", i, st.Seq, want[i])
		}
	}
	// the sums cover the steps left out: stage 1 has 2999 calls under it, stage 3001 has 2999
	for _, st := range d.Steps[:3] {
		if st.Kind == "stage" && math.Abs(st.Sum.Cost-2.999) > 1e-9 {
			t.Fatalf("stage %d sums %.4f, want 2.999 over the steps left out too", st.Seq, st.Sum.Cost)
		}
	}
}

// The result of a run and its history come with the words of the current version of the agent; an id
// the version no longer names comes without them.
func TestDetailOutcome(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	if _, err := registry.Apply(ctx, s.pool, registry.Agent{Name: "alpha", Team: "t"}, "1.1.0", "s2",
		[]byte(`{"scenarios": {"s": {"outcomes": [{"id": "done", "label": "Ticket created", "polarity": "positive"}]}}}`)); err != nil {
		t.Fatal(err)
	}
	id := s.add(run{})
	for _, q := range []string{`
		UPDATE runs SET outcomes_declared = true, outcome_id = 'done', outcome_polarity = 'positive', outcome_source = 'action',
		       outcome_at = now(), eff_polarity = 'positive' WHERE id = $1::uuid`, `
		INSERT INTO run_outcomes (run_id, outcome, polarity, source, accepted) VALUES
		  ($1::uuid, 'gone', 'negative', 'agent', true), ($1::uuid, 'done', 'positive', 'action', true), ($1::uuid, 'gone', 'negative', 'agent', false)`} {
		if _, err := s.pool.Exec(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.j.For(everything).Detail(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := d.Outcome
	if o == nil || o.ID != "done" || o.Label == nil || *o.Label != "Ticket created" || o.Polarity != "positive" || o.Source != "action" || o.At.IsZero() {
		t.Fatalf("outcome %+v", o)
	}
	if d.Run.OutcomeLabel == nil || *d.Run.OutcomeLabel != "Ticket created" || d.Run.Polarity == nil || *d.Run.Polarity != "positive" {
		t.Fatalf("run row %+v", d.Run.Run)
	}
	h := d.OutcomeHistory
	if len(h) != 3 || h[0].ID != "gone" || h[0].Label != nil || !*h[0].Accepted || h[1].Label == nil || *h[2].Accepted {
		t.Fatalf("history %+v", h)
	}
}

// The ratings of a run come as their history, oldest first; a rating taken back is a row with no
// value, revoked.
func TestDetailRatings(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	id := s.add(run{})
	if d, err := s.j.For(everything).Detail(ctx, id, nil); err != nil || d.Ratings == nil || len(d.Ratings) != 0 {
		t.Fatalf("no ratings: %+v %v", d.Ratings, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO run_ratings (run_id, person, value) VALUES
		($1::uuid, 'alice', 1), ($1::uuid, 'bob', -1), ($1::uuid, 'bob', NULL)`, id); err != nil {
		t.Fatal(err)
	}
	d, err := s.j.For(everything).Detail(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := d.Ratings
	if len(r) != 3 || r[0].Person != "alice" || r[0].Value == nil || *r[0].Value != "up" || r[0].Revoked ||
		r[1].Value == nil || *r[1].Value != "down" || r[2].Person != "bob" || r[2].Value != nil || !r[2].Revoked || r[2].At.IsZero() {
		t.Fatalf("ratings %+v", r)
	}
}
