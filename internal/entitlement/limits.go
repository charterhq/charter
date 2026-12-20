package entitlement

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Do checks the action of name in tx, the transaction of the action: the switches, then the limits.
// A gauge is counted after the action wrote its row (a new agent, a new member) under a lock of the
// name in the organization, so two actions at once see each other. A meter adds one to the day of
// each limited scope and sums the windows. A refusal is *Denied and nothing of the check stays in
// tx: the caller rolls the action back, or keeps it as refused (a run of a schedule).
func (p *Points) Do(ctx context.Context, tx pgx.Tx, n Name, s Subject) error {
	if p == nil || n.d == nil {
		return nil
	}
	a := p.Answer(ctx, n, s)
	if a.Denied != nil {
		return a.Denied
	}
	if len(a.Bounds) == 0 {
		return nil
	}
	switch n.d.Kind {
	case Gauge:
		return p.gauge(ctx, tx, n, s, a.Bounds)
	case Meter:
		return p.meter(ctx, tx, n, s, a.Bounds, 1)
	}
	return nil
}

// Within checks a meter counted after the fact (tokens) before an action that would add to it: a
// window already at its limit refuses; nothing is counted.
func (p *Points) Within(ctx context.Context, tx pgx.Tx, n Name, s Subject) error {
	if p == nil || n.d == nil {
		return nil
	}
	a := p.Answer(ctx, n, s)
	if a.Denied != nil {
		return a.Denied
	}
	for _, b := range a.Bounds {
		used, err := windowSum(ctx, tx, n, s, b.Limit)
		if err != nil {
			return err
		}
		if b.N <= 0 || used >= b.N {
			return b.denied(n, used)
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
	a := p.Answer(ctx, n, s)
	for _, per := range pers(a.Bounds) {
		if err := addDay(ctx, tx, n, s, per, amount); err != nil {
			return err
		}
	}
	return nil
}

// pers are the scopes bounds count by, each once and in the order of bounds: a day and a month on one
// scope count one row.
func pers(bounds []Bound) []Per {
	var out []Per
	for _, b := range bounds {
		if !contains(out, b.Per) {
			out = append(out, b.Per)
		}
	}
	return out
}

// applicable are the bounds that apply to s: of a period and a scope the name allows, with the key of
// the scope known (a schedule has no account to count by).
func (p *Points) applicable(n Name, s Subject, bounds []Bound) []Bound {
	var out []Bound
	for _, b := range bounds {
		if !contains(n.d.Pers, b.Per) || n.d.Kind == Meter && !contains(n.d.Periods, b.Period) || perKey(s, b.Per) == "" {
			p.log.Warn("entitlement limit does not apply", "entitlement", n.d.Name, "per", b.Per, "period", b.Period, "source", b.Source)
			continue
		}
		out = append(out, b)
	}
	return out
}

func (p *Points) gauge(ctx context.Context, tx pgx.Tx, n Name, s Subject, bounds []Bound) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('entitlement:' || $1::text || ':' || $2, 0))`, s.Org, n.d.Name); err != nil {
		return err
	}
	counted := map[Per]int64{}
	for _, b := range bounds {
		n2, ok := counted[b.Per]
		if !ok {
			var err error
			if n2, err = n.d.Count(ctx, tx, s, b.Per); err != nil {
				return err
			}
			counted[b.Per] = n2
		}
		// the action is counted already: more than the limit means it is one too many
		if n2 > b.N {
			return b.denied(n, n2-1)
		}
	}
	return nil
}

func (p *Points) meter(ctx context.Context, tx pgx.Tx, n Name, s Subject, bounds []Bound, amount int64) error {
	// a savepoint: a refusal takes the count back, even when the caller keeps the action as refused
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	// rows in one order (org, then agent, then account): two actions never wait for each other
	// crosswise; each scope is counted once, however many windows bound it
	for _, per := range pers(bounds) {
		if err := addDay(ctx, sp, n, s, per, amount); err != nil {
			return err
		}
	}
	for _, b := range bounds {
		used, err := windowSum(ctx, sp, n, s, b.Limit)
		if err != nil {
			return err
		}
		if used > b.N {
			return b.denied(n, used-amount)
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
