package journal_test

import (
	"context"
	"math"
	"testing"

	"github.com/charterhq/charter/internal/journal"
)

// steps writes n rows under run id: stages at the given seqs, every other row a tool call under the
// stage before it, cost 0.001 each; the rows at failed have status failed.
func (s *stand) steps(id string, n int, stages []int64, failed ...int64) {
	s.t.Helper()
	_, err := s.pool.Exec(context.Background(), `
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
	if _, err := s.pool.Exec(context.Background(), `UPDATE runs SET steps = $2 WHERE id = $1::uuid`, id, n); err != nil {
		s.t.Fatal(err)
	}
}

func TestDetailDisplayRule(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := context.Background()

	small := s.add(run{})
	s.steps(small, 12, []int64{1, 7}, 3)
	d, err := s.j.Detail(ctx, small, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.StepsTotal != 12 || d.StepsTruncated || len(d.Steps) != 12 {
		t.Fatalf("small run: total %d, truncated %v, shown %d", d.StepsTotal, d.StepsTruncated, len(d.Steps))
	}

	big := s.add(run{})
	s.steps(big, 6000, []int64{1, 3001}, 10)
	d, err = s.j.Detail(ctx, big, nil)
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
