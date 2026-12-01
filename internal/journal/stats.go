package journal

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Numbers are the raw numbers of a window; shares, deltas and the 5% threshold are the UI's.
// The fields of the benefit come with the results of runs (S3a) and are zero until then.
type Numbers struct {
	Runs            int64   `json:"runs"`
	Finished        int64   `json:"finished"`
	OK              int64   `json:"ok"`
	P50MS           float64 `json:"p50_ms"`
	P95MS           float64 `json:"p95_ms"`
	TokensIn        int64   `json:"tokens_in"`
	TokensOut       int64   `json:"tokens_out"`
	Cost            float64 `json:"cost"`
	CostUnknownRuns int64   `json:"cost_unknown_runs"`

	BenefitBase      int64   `json:"benefit_base"`
	Positive         int64   `json:"positive"`
	PositiveCost     float64 `json:"positive_cost"`
	PositiveKnown    int64   `json:"positive_known"`
	NoOutcome        int64   `json:"no_outcome"`
	DeclaredCost     float64 `json:"declared_cost"`
	DeclaredPositive int64   `json:"declared_positive"`
	DeclaredBase     int64   `json:"declared_base"`

	Stuck int64 `json:"stuck"`
}

// Stats are the numbers of the window and of the window of the same length before it.
type Stats struct {
	Window        Numbers   `json:"window"`
	Previous      Numbers   `json:"previous"`
	RetentionDays int       `json:"retention_days"`
	AsOf          time.Time `json:"as_of"`
}

// Stats counts both windows in one scan of the covering index. Finished runs are done ones except
// skipped and suspended; the durations leave out the wait for an approval. Stuck runs of the previous
// window are its runs stuck now.
func (j *Reader) Stats(ctx context.Context, f Filter) (Stats, error) {
	st := Stats{RetentionDays: j.opt.RetentionDays}
	err := j.read(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&st.AsOf); err != nil {
			return err
		}
		stuck, err := j.stuck(ctx, tx)
		if err != nil {
			return err
		}
		both := f
		both.From = f.From.Add(-f.Window())
		q := &query{}
		cond := both.where(q, stuck, "")
		split, stuckIDs := q.arg(f.From), q.arg(stuck)
		const finished = `r.state = 'done' AND r.status NOT IN ('skipped', 'suspended')`
		const ms = `(extract(epoch FROM r.finished_at - r.started_at) * 1000 - r.wait_ms)`
		nums := func(side string) string {
			in := `(r.received_at ` + side + ` ` + split + `)`
			return `count(*) FILTER (WHERE ` + in + `),
				count(*) FILTER (WHERE ` + in + ` AND ` + finished + `),
				count(*) FILTER (WHERE ` + in + ` AND r.state = 'done' AND r.status = 'ok'),
				coalesce(percentile_cont(ARRAY[0.5, 0.95]) WITHIN GROUP (ORDER BY ` + ms + `)
				         FILTER (WHERE ` + in + ` AND ` + finished + ` AND r.started_at IS NOT NULL), ARRAY[0, 0]::float8[]),
				coalesce(sum(r.tokens_in) FILTER (WHERE ` + in + `), 0),
				coalesce(sum(r.tokens_out) FILTER (WHERE ` + in + `), 0),
				coalesce(sum(r.cost) FILTER (WHERE ` + in + `), 0),
				count(*) FILTER (WHERE ` + in + ` AND r.cost_unknown),
				count(*) FILTER (WHERE ` + in + ` AND r.id = ANY(` + stuckIDs + `::uuid[]))`
		}
		var wp, pp []float64
		w, p := &st.Window, &st.Previous
		if err := tx.QueryRow(ctx, `SELECT `+nums(">=")+`, `+nums("<")+` FROM runs r WHERE `+cond, q.args...).Scan(
			&w.Runs, &w.Finished, &w.OK, &wp, &w.TokensIn, &w.TokensOut, &w.Cost, &w.CostUnknownRuns, &w.Stuck,
			&p.Runs, &p.Finished, &p.OK, &pp, &p.TokensIn, &p.TokensOut, &p.Cost, &p.CostUnknownRuns, &p.Stuck); err != nil {
			return err
		}
		w.P50MS, w.P95MS = wp[0], wp[1]
		p.P50MS, p.P95MS = pp[0], pp[1]
		return nil
	})
	return st, err
}
