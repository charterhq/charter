// Package budget keeps how many requests an hour go out with the key of an owner, over every replica.
package budget

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
)

// New is the counter of a replica: core is its name, per requests an hour, 0 – DefaultRate.
func New(pool *pgxpool.Pool, core string, per int, log *slog.Logger) *Budget {
	if per <= 0 {
		per = DefaultRate
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Budget{pool: pool, core: core, log: log, per: per, used: map[string]*window{}, orgs: map[string]uuid.UUID{}, others: map[string]int{}}
}

// DefaultRate is CHARTER_ACCESS_RATE without a value: requests an hour.
const DefaultRate = 600

// syncEvery is how often a replica writes its counts and reads the others'.
const syncEvery = time.Minute

// Budget counts the requests of each access or connection in a sliding hour: a script in a loop or the checks
// of the core do not burn the key at the system. Its own requests a replica counts exactly; those of the
// other replicas it reads from the base once a minute.
type Budget struct {
	pool *pgxpool.Pool
	core string
	log  *slog.Logger

	per    int
	orgs   map[string]uuid.UUID // whose an id is; none – of the installation the base says
	mu     sync.Mutex
	used   map[string]*window
	others map[string]int // requests of the last hour the other replicas counted, by access
}

type window struct{ times []time.Time }

// trim drops the requests older than an hour; w is held under the lock of the budget.
func (w *window) trim(now time.Time) {
	cut := 0
	for cut < len(w.times) && now.Sub(w.times[cut]) > time.Hour {
		cut++
	}
	w.times = w.times[cut:]
}

// Limit is one of the bounds a request counts in: the hour of ID holds Times the rate.
type Limit struct {
	ID    string
	Times int
}

// Take counts one request of id in the organization; false when its hour is full.
func (b *Budget) Take(org uuid.UUID, id string) bool {
	return b.TakeAll(org, Limit{ID: id, Times: 1}) < 0
}

// TakeAll counts one request in every limit, or in none: then it is the number of the first one that is full. -1 – counted.
func (b *Budget) TakeAll(org uuid.UUID, limits ...Limit) int {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, l := range limits {
		w := b.used[l.ID]
		if w == nil {
			w = &window{}
			b.used[l.ID], b.orgs[l.ID] = w, org
		}
		w.trim(now)
		if len(w.times)+b.others[l.ID] >= b.per*l.Times {
			return i
		}
	}
	for _, l := range limits {
		w := b.used[l.ID]
		w.times = append(w.times, now)
	}
	return -1
}

// minuteCount is the requests of one access in one minute as this replica counted them.
type minuteCount struct {
	org    uuid.UUID
	access string
	minute time.Time
	count  int
}

// counts is the requests of the last hour of this replica by access and minute.
func (b *Budget) counts() []minuteCount {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []minuteCount
	for id, w := range b.used {
		w.trim(now)
		if len(w.times) == 0 {
			delete(b.used, id)
			delete(b.orgs, id)
			continue
		}
		for _, t := range w.times {
			m := t.Truncate(time.Minute)
			if n := len(out); n > 0 && out[n-1].access == id && out[n-1].minute.Equal(m) {
				out[n-1].count++
				continue
			}
			out = append(out, minuteCount{org: b.orgs[id], access: id, minute: m, count: 1})
		}
	}
	return out
}

// Sync writes the counts of this replica and reads those of the others; every replica runs it,
// every statement is safe to repeat.
func (b *Budget) Sync(ctx context.Context) error {
	ctx = tenant.System(ctx, tenant.Work) // the counts are of every organization
	counts := b.counts()
	batch := &pgx.Batch{}
	for _, c := range counts {
		batch.Queue(`INSERT INTO integration_access_requests (access_id, minute, core, count, org_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (access_id, minute, core) DO UPDATE SET count = EXCLUDED.count`, c.access, c.minute, b.core, c.count, c.org)
	}
	batch.Queue(`DELETE FROM integration_access_requests WHERE minute < now() - interval '2 hours'`)
	if err := b.pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	rows, err := b.pool.Query(ctx, `SELECT access_id::text, sum(count)::int FROM integration_access_requests
		WHERE core <> $1 AND minute > now() - interval '1 hour' GROUP BY access_id`, b.core)
	if err != nil {
		return err
	}
	others := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return err
		}
		others[id] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	b.others = others
	b.mu.Unlock()
	return nil
}

// Run syncs until ctx ends.
func (b *Budget) Run(ctx context.Context) {
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := b.Sync(ctx); err != nil && ctx.Err() == nil {
				b.log.Warn("the budget of accesses", "err", err)
			}
		}
	}
}
