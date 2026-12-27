package metrics

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/tenant"
)

const (
	// every is how often a core reads the numbers of the installation, however often it is scraped.
	every = 15 * time.Second
	// readTimeout bounds one reading.
	readTimeout = 2 * time.Second
	// stale is the age at which the numbers are no longer told: a queue that stands at zero because nobody
	// can count it would calm people down.
	stale = time.Minute
	// queueMost is how many waiting jobs are counted: more is as bad.
	queueMost = 10000
)

// installation is what every core sees alike, at one moment.
type installation struct {
	at      time.Time
	queue   map[string]waiting // by kind: step, other
	scripts waiting
	cores   map[string]int // by state: running, draining, lost
	runners map[string]int // by pool
	lag     *float64       // nil without a store of the journal
}

type waiting struct{ jobs, oldest float64 }

const sameEverywhere = " The same on every core: take max, not sum."

var (
	queueJobs     = prometheus.NewDesc("charter_installation_queue_jobs", "Jobs that wait for a free place, up to 10000, by kind: step, other."+sameEverywhere, []string{"kind"}, nil)
	queueOldest   = prometheus.NewDesc("charter_installation_queue_oldest_seconds", "How long the oldest waiting job waits, by kind."+sameEverywhere, []string{"kind"}, nil)
	coresDesc     = prometheus.NewDesc("charter_installation_cores", "Cores by state: running, draining, lost. A lost core is forgotten after a day."+sameEverywhere, []string{"state"}, nil)
	runnersDesc   = prometheus.NewDesc("charter_installation_runners", "Connected runners of scripts, by pool; 0 for a pool without any."+sameEverywhere, []string{"pool"}, nil)
	scriptsOldest = prometheus.NewDesc("charter_installation_script_queue_oldest_seconds", "How long the oldest call of a script waits for a runner."+sameEverywhere, nil, nil)
	lagDesc       = prometheus.NewDesc("charter_installation_journal_lag_seconds", "Age of the oldest finished run the store of the journal does not have yet."+sameEverywhere, nil, nil)
)

// shared gives the last reading of the installation, without asking the database.
type shared struct{ m *Metrics }

func (shared) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{queueJobs, queueOldest, coresDesc, runnersDesc, scriptsOldest, lagDesc} {
		ch <- d
	}
}

func (s shared) Collect(ch chan<- prometheus.Metric) {
	in := s.m.seen.Load()
	if in == nil || time.Since(in.at) > stale {
		return
	}
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	for kind, w := range in.queue {
		gauge(queueJobs, w.jobs, kind)
		gauge(queueOldest, w.oldest, kind)
	}
	for state, n := range in.cores {
		gauge(coresDesc, float64(n), state)
	}
	for pool, n := range in.runners {
		gauge(runnersDesc, float64(n), pool)
	}
	gauge(scriptsOldest, in.scripts.oldest)
	if in.lag != nil {
		gauge(lagDesc, *in.lag)
	}
}

// Watch reads the numbers of the installation until ctx ends. pool is not the one the steps use; journal says the
// journal has a store besides the database.
func (m *Metrics) Watch(ctx context.Context, pool *pgxpool.Pool, journal bool, log *slog.Logger) {
	if m == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	failing := false
	for {
		err := m.Read(ctx, pool, journal)
		if err != nil && !failing && ctx.Err() == nil {
			log.Warn("metrics: the numbers of the installation not read", "err", err)
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Read reads the numbers of the installation once.
func (m *Metrics) Read(ctx context.Context, pool *pgxpool.Pool, journal bool) error {
	ctx, cancel := context.WithTimeout(tenant.System(ctx, tenant.Installation), readTimeout)
	defer cancel()
	in, err := read(ctx, pool, journal)
	if err != nil {
		m.databaseUp.Set(0)
		return err
	}
	m.databaseUp.Set(1)
	m.seen.Store(in)
	return nil
}

func read(ctx context.Context, pool *pgxpool.Pool, journal bool) (*installation, error) {
	in := &installation{at: time.Now(), queue: map[string]waiting{"step": {}, "other": {}},
		cores: map[string]int{"running": 0, "draining": 0, "lost": 0}, runners: map[string]int{}}
	b := &pgx.Batch{}
	// the order of the queue, by its index: the first are the oldest
	b.Queue(`SELECT CASE WHEN kind = 'charter_run_step' THEN 'step' ELSE 'other' END, count(*)::float8, greatest(extract(epoch FROM now() - min(scheduled_at)), 0)::float8
		FROM (SELECT kind, scheduled_at FROM river_job WHERE state = 'available' AND queue IN ('default', 'memory') AND priority = 1 ORDER BY scheduled_at, id LIMIT $1) q GROUP BY 1`, queueMost).
		Query(func(rows pgx.Rows) error {
			var kind string
			var w waiting
			_, err := pgx.ForEachRow(rows, []any{&kind, &w.jobs, &w.oldest}, func() error { in.queue[kind] = w; return nil })
			return err
		})
	b.Queue(`SELECT CASE WHEN seen_at < now() - $1 * interval '1 second' THEN 'lost' ELSE state END, count(*)::int FROM core_replicas GROUP BY 1`, replica.LostAfter.Seconds()).
		Query(func(rows pgx.Rows) error { return counts(rows, in.cores) })
	b.Queue(`SELECT p.name, count(r.instance)::int FROM script_pools p LEFT JOIN script_runners r ON r.pool = p.name AND r.state <> 'away' GROUP BY 1`).
		Query(func(rows pgx.Rows) error { return counts(rows, in.runners) })
	b.Queue(`SELECT coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 FROM script_calls WHERE state = 'queued'`).
		QueryRow(func(row pgx.Row) error { return row.Scan(&in.scripts.oldest) })
	if journal {
		in.lag = new(float64)
		b.Queue(`SELECT coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 FROM journal_outbox WHERE shipped_at IS NULL`).
			QueryRow(func(row pgx.Row) error { return row.Scan(in.lag) })
	}
	if err := pool.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	return in, nil
}

func counts(rows pgx.Rows, to map[string]int) error {
	var name string
	var n int
	_, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error { to[name] = n; return nil })
	return err
}
