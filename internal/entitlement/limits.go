package entitlement

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Do checks the action of name in tx, the transaction of the action: the switch, then the limits.
// A gauge is counted after the action wrote its row (a new agent, a new member) under a lock of the
// name in the organization, so two actions at once see each other. A meter adds one to the day of
// each limited window and sums the window. A refusal is *Denied and nothing of the check stays in
// tx: the caller rolls the action back, or keeps it as refused (a run of a schedule).
func (p *Points) Do(ctx context.Context, tx pgx.Tx, n Name, s Subject) error {
	if p == nil || n.d == nil {
		return nil
	}
	d := p.decide(ctx, n, s)
	if !d.Allowed {
		return &Denied{Entitlement: n.d.Name, Reason: "disabled", Source: "resolver"}
	}
	limits := p.applicable(n, s, d.Limits)
	if len(limits) == 0 {
		return nil
	}
	switch n.d.Kind {
	case Gauge:
		return p.gauge(ctx, tx, n, s, limits)
	case Meter:
		return p.meter(ctx, tx, n, s, limits, 1)
	}
	return nil
}

// Within checks a meter counted after the fact (tokens) before an action that would add to it: a
// window already at its limit refuses; nothing is counted.
func (p *Points) Within(ctx context.Context, tx pgx.Tx, n Name, s Subject) error {
	if p == nil || n.d == nil {
		return nil
	}
	d := p.decide(ctx, n, s)
	if !d.Allowed {
		return &Denied{Entitlement: n.d.Name, Reason: "disabled", Source: "resolver"}
	}
	for _, l := range p.applicable(n, s, d.Limits) {
		used, err := windowSum(ctx, tx, n, s, l)
		if err != nil {
			return err
		}
		if l.N <= 0 || used >= l.N {
			return &Denied{Entitlement: n.d.Name, Reason: "limit", Source: "resolver", Limit: l.N, Used: used, Period: l.Period, Per: l.Per}
		}
	}
	return nil
}

// Record counts amount of a meter after the fact (the tokens of a step): it never refuses; the next
// action that checks the meter sees it. Nothing is written while no limit is set.
func (p *Points) Record(ctx context.Context, tx pgx.Tx, n Name, s Subject, amount int64) error {
	if p == nil || n.d == nil || n.d.Kind != Meter || amount <= 0 {
		return nil
	}
	limits := p.applicable(n, s, p.decide(ctx, n, s).Limits)
	for _, l := range limits {
		if err := addDay(ctx, tx, n, s, l.Per, amount); err != nil {
			return err
		}
	}
	return nil
}

// applicable are the limits that apply to s: of a period and a scope the name allows, with the key of
// the scope known (a schedule has no account to count by).
func (p *Points) applicable(n Name, s Subject, limits []Limit) []Limit {
	var out []Limit
	for _, l := range limits {
		if !contains(n.d.Pers, l.Per) || n.d.Kind == Meter && !contains(n.d.Periods, l.Period) || perKey(s, l.Per) == "" {
			p.log.Warn("entitlement limit does not apply", "entitlement", n.d.Name, "per", l.Per, "period", l.Period)
			continue
		}
		out = append(out, l)
	}
	return out
}

func (p *Points) gauge(ctx context.Context, tx pgx.Tx, n Name, s Subject, limits []Limit) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('entitlement:' || $1::text || ':' || $2, 0))`, s.Org, n.d.Name); err != nil {
		return err
	}
	for _, l := range limits {
		n2, err := n.d.Count(ctx, tx, s, l.Per)
		if err != nil {
			return err
		}
		// the action is counted already: more than the limit means it is one too many
		if n2 > l.N {
			return &Denied{Entitlement: n.d.Name, Reason: "limit", Source: "resolver", Limit: l.N, Used: n2 - 1, Per: l.Per}
		}
	}
	return nil
}

func (p *Points) meter(ctx context.Context, tx pgx.Tx, n Name, s Subject, limits []Limit, amount int64) error {
	// a savepoint: a refusal takes the count back, even when the caller keeps the action as refused
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	// rows in one order (org, then agent, then account): two actions never wait for each other crosswise
	for _, per := range []Per{PerOrg, PerAgent, PerAccount} {
		for _, l := range limits {
			if l.Per != per {
				continue
			}
			if err := addDay(ctx, sp, n, s, l.Per, amount); err != nil {
				return err
			}
			used, err := windowSum(ctx, sp, n, s, l)
			if err != nil {
				return err
			}
			if used > l.N {
				return &Denied{Entitlement: n.d.Name, Reason: "limit", Source: "resolver", Limit: l.N, Used: used - amount, Period: l.Period, Per: l.Per}
			}
		}
	}
	return sp.Commit(ctx)
}

// today is the day of a meter: the date in UTC.
const today = `(now() AT TIME ZONE 'UTC')::date`

func addDay(ctx context.Context, q pgx.Tx, n Name, s Subject, per Per, amount int64) error {
	_, err := q.Exec(ctx, `INSERT INTO entitlement_usage (org_id, name, per, per_key, day, amount) VALUES ($1, $2, $3, $4, `+today+`, $5)
		ON CONFLICT (org_id, name, per, per_key, day) DO UPDATE SET amount = entitlement_usage.amount + excluded.amount`,
		s.Org, n.d.Name, string(per), perKey(s, per), amount)
	return err
}

// windowSum is what the meter counted in the window of l: today for a day, the last 30 days for a month.
func windowSum(ctx context.Context, q pgx.Tx, n Name, s Subject, l Limit) (int64, error) {
	from := today
	if l.Period == Month {
		from = today + ` - 29`
	}
	var used int64
	err := q.QueryRow(ctx, `SELECT coalesce(sum(amount), 0) FROM entitlement_usage
		WHERE org_id = $1 AND name = $2 AND per = $3 AND per_key = $4 AND day >= `+from,
		s.Org, n.d.Name, string(l.Per), perKey(s, l.Per)).Scan(&used)
	return used, err
}

// Used is what a limit of name counts now for s, for the UI: the gauge counted, the window of a meter
// summed; nil when the scope of the limit is not known (a limit per agent asked without one).
func (p *Points) Used(ctx context.Context, q pgx.Tx, n Name, s Subject, l Limit) (*int64, error) {
	if perKey(s, l.Per) == "" {
		return nil, nil
	}
	var used int64
	var err error
	switch n.d.Kind {
	case Gauge:
		used, err = n.d.Count(ctx, q, s, l.Per)
	case Meter:
		used, err = windowSum(ctx, q, n, s, l)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("entitlement %s: %w", n.d.Name, err)
	}
	return &used, nil
}

func perKey(s Subject, per Per) string {
	switch per {
	case PerOrg:
		if s.Org != uuid.Nil {
			return s.Org.String()
		}
	case PerAgent:
		return s.Agent
	case PerAccount:
		if s.Account != uuid.Nil {
			return s.Account.String()
		}
	}
	return ""
}

func contains[T comparable](xs []T, x T) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// UsageStore reads what the limits of a subject count now, for the UI; only the organization of the
// subject is read.
type UsageStore struct {
	Pool   *pgxpool.Pool
	Points *Points
}

// Used is Points.Used in a transaction of its own.
func (u *UsageStore) Used(ctx context.Context, n Name, s Subject, l Limit) (*int64, error) {
	tx, err := u.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return u.Points.Used(ctx, tx, n, s, l)
}
