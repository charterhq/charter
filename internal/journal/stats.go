package journal

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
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

// Parts of the numbers in SQL over runs r.
const (
	finishedExpr = `r.state = 'done' AND r.status NOT IN ('skipped', 'suspended')`
	// the base of the benefit (Terms): finished, not a shadow, with an effective polarity or results
	// declared; a turn of a conversation only with an effective polarity
	baseExpr = `(` + finishedExpr + ` AND NOT r.shadow AND (r.eff_polarity IS NOT NULL OR r.outcomes_declared)
		AND (r.trigger_type <> 'message' OR r.eff_polarity IS NOT NULL))`
	positiveExpr = baseExpr + ` AND r.eff_polarity = 'positive'`
	msExpr       = `(extract(epoch FROM r.finished_at - r.started_at) * 1000 - r.wait_ms)`
)

// Stats counts both windows. Finished runs are done ones except skipped and suspended; the durations
// leave out the wait for an approval. Stuck runs of the previous window are its runs stuck now. The
// numbers and the cost of the benefit are two scans of the covering index, run at once on two
// connections of the journal.
func (j *Reader) stats(ctx context.Context, f Filter) (Stats, error) {
	st := Stats{RetentionDays: j.opt.RetentionDays}
	var stuck []string
	if err := j.read(ctx, func(tx pgx.Tx) (err error) {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&st.AsOf); err != nil {
			return err
		}
		stuck, err = j.stuck(ctx, tx)
		return err
	}); err != nil {
		return st, err
	}
	both := f
	both.From = f.From.Add(-f.Window())
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return j.read(gctx, func(tx pgx.Tx) error { return numbers(gctx, tx, both, f.From, stuck, &st) })
	})
	g.Go(func() error {
		return j.read(gctx, func(tx pgx.Tx) error { return declaredCost(gctx, tx, both, f.From, stuck, &st) })
	})
	return st, g.Wait()
}

// numbers counts the runs of both windows in one scan: split is where the window starts.
func numbers(ctx context.Context, tx pgx.Tx, both Filter, from time.Time, stuck []string, st *Stats) error {
	q := &query{}
	cond := both.where(q, stuck, "")
	split, stuckIDs := q.arg(from), q.arg(stuck)
	nums := func(side string) string {
		in := `(r.received_at ` + side + ` ` + split + `)`
		return `count(*) FILTER (WHERE ` + in + `),
			count(*) FILTER (WHERE ` + in + ` AND ` + finishedExpr + `),
			count(*) FILTER (WHERE ` + in + ` AND r.state = 'done' AND r.status = 'ok'),
			coalesce(percentile_cont(ARRAY[0.5, 0.95]) WITHIN GROUP (ORDER BY ` + msExpr + `)
			         FILTER (WHERE ` + in + ` AND ` + finishedExpr + ` AND r.started_at IS NOT NULL), ARRAY[0, 0]::float8[]),
			coalesce(sum(r.tokens_in) FILTER (WHERE ` + in + `), 0),
			coalesce(sum(r.tokens_out) FILTER (WHERE ` + in + `), 0),
			coalesce(sum(r.cost) FILTER (WHERE ` + in + `), 0),
			count(*) FILTER (WHERE ` + in + ` AND r.cost_unknown),
			count(*) FILTER (WHERE ` + in + ` AND r.id = ANY(` + stuckIDs + `::uuid[])),
			count(*) FILTER (WHERE ` + in + ` AND ` + baseExpr + `),
			count(*) FILTER (WHERE ` + in + ` AND ` + positiveExpr + `),
			coalesce(sum(r.cost) FILTER (WHERE ` + in + ` AND ` + positiveExpr + ` AND NOT r.cost_unknown), 0),
			count(*) FILTER (WHERE ` + in + ` AND ` + positiveExpr + ` AND NOT r.cost_unknown),
			count(*) FILTER (WHERE ` + in + ` AND ` + baseExpr + ` AND r.eff_polarity IS NULL)`
	}
	var wp, pp []float64
	w, p := &st.Window, &st.Previous
	if err := tx.QueryRow(ctx, `SELECT `+nums(">=")+`, `+nums("<")+` FROM runs r WHERE `+cond, q.args...).Scan(
		&w.Runs, &w.Finished, &w.OK, &wp, &w.TokensIn, &w.TokensOut, &w.Cost, &w.CostUnknownRuns, &w.Stuck,
		&w.BenefitBase, &w.Positive, &w.PositiveCost, &w.PositiveKnown, &w.NoOutcome,
		&p.Runs, &p.Finished, &p.OK, &pp, &p.TokensIn, &p.TokensOut, &p.Cost, &p.CostUnknownRuns, &p.Stuck,
		&p.BenefitBase, &p.Positive, &p.PositiveCost, &p.PositiveKnown, &p.NoOutcome); err != nil {
		return err
	}
	w.P50MS, w.P95MS = wp[0], wp[1]
	p.P50MS, p.P95MS = pp[0], pp[1]
	return nil
}

// declaredCost is the cost of the benefit of both windows: all finished runs but skipped of the
// agents that declare results in the window under the filters, against their positive runs of the
// base.
func declaredCost(ctx context.Context, tx pgx.Tx, both Filter, from time.Time, stuck []string, st *Stats) error {
	q := &query{}
	cond := both.where(q, stuck, "")
	split := q.arg(from)
	rows, err := tx.Query(ctx, `
		WITH a AS (
			SELECT r.received_at >= `+split+` AS w, r.agent, bool_or(r.outcomes_declared) AS declared,
			       coalesce(sum(r.cost) FILTER (WHERE r.state = 'done' AND r.status <> 'skipped'), 0) AS cost,
			       count(*) FILTER (WHERE `+positiveExpr+`) AS positive, count(*) FILTER (WHERE `+baseExpr+`) AS base
			FROM runs r WHERE `+cond+` GROUP BY 1, 2)
		SELECT w, sum(cost)::float8, sum(positive)::bigint, sum(base)::bigint FROM a WHERE declared GROUP BY w`, q.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var side bool
		var cost float64
		var pos, b int64
		if err := rows.Scan(&side, &cost, &pos, &b); err != nil {
			return err
		}
		n := &st.Previous
		if side {
			n = &st.Window
		}
		n.DeclaredCost, n.DeclaredPositive, n.DeclaredBase = cost, pos, b
	}
	return rows.Err()
}
