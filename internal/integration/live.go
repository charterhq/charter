package integration

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

// Freshness of the snapshot a replica may call functions with side effects on.
const (
	PollPeriod = time.Second
	MaxStale   = 5 * time.Second
)

// Live holds the snapshot of the registry a replica works with. It reads integrations_state once a
// second; on a new generation it reads the registry, loads the secrets it names and only then swaps
// the snapshot, so a new server is never seen without its key.
type Live struct {
	cur   atomic.Pointer[liveState]
	pool  *pgxpool.Pool
	store *secret.Store
	log   *slog.Logger
	now   func() time.Time

	mu        sync.Mutex // one reload at a time
	changed   chan struct{}
	valuesGen int64 // values_generation seen last: a write of a db value elsewhere reads them again
}

type liveState struct {
	snap      *Snapshot
	confirmed time.Time
	static    bool
}

// StaticLive is a registry that never changes and is always confirmed: tests and the empty registry.
func StaticLive(s *Snapshot) *Live {
	if s == nil {
		s = NewSnapshot(Snapshot{})
	}
	l := &Live{now: time.Now, changed: make(chan struct{}, 1)}
	l.cur.Store(&liveState{snap: s, static: true})
	return l
}

// NewLive reads the registry and loads its secrets.
func NewLive(ctx context.Context, pool *pgxpool.Pool, store *secret.Store, log *slog.Logger) (*Live, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	l := &Live{pool: pool, store: store, log: log, now: time.Now, changed: make(chan struct{}, 1)}
	snap, err := l.read(ctx)
	if err != nil {
		return nil, err
	}
	l.cur.Store(&liveState{snap: snap, confirmed: l.now()})
	return l, nil
}

// read reads the registry and loads its secrets, before anybody sees it.
func (l *Live) read(ctx context.Context) (*Snapshot, error) {
	ctx = tenant.System(ctx, tenant.Startup) // the accesses and keys of every organization
	snap, err := LoadSnapshot(ctx, l.pool)
	if err != nil {
		return nil, err
	}
	if l.store != nil {
		l.store.Load(ctx, snap.LiteralRefs())
	}
	return snap, nil
}

// LiteralRefs are the references of the snapshot that are not templates.
func (s *Snapshot) LiteralRefs() []secret.Ref {
	var out []secret.Ref
	for _, sec := range s.Secrets {
		if r, err := secret.ParseRef(sec.Ref); err == nil && !r.Template {
			out = append(out, r)
		}
	}
	return append(append(append(out, s.accessRefs()...), s.connectionRefs()...), s.linkRefs...)
}

// Snapshot is the current snapshot; never nil.
func (l *Live) Snapshot() *Snapshot {
	if l == nil {
		return NewSnapshot(Snapshot{})
	}
	return l.cur.Load().snap
}

// Fresh says the snapshot was confirmed against the database within MaxStale; a static one always is.
func (l *Live) Fresh() bool {
	if l == nil {
		return true
	}
	st := l.cur.Load()
	return st.static || l.now().Sub(st.confirmed) <= MaxStale
}

// Changed is signalled after a new generation swapped in.
func (l *Live) Changed() <-chan struct{} { return l.changed }

// Sync confirms the snapshot against the database now and reloads it on a new generation. Before an
// action the guard calls it; a failure means the action is not sent.
func (l *Live) Sync(ctx context.Context) error {
	if l == nil || l.pool == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var gen, values int64
	if err := l.pool.QueryRow(ctx, `SELECT generation, values_generation FROM integrations_state`).Scan(&gen, &values); err != nil {
		return err
	}
	if values != l.valuesGen {
		if l.store != nil {
			l.store.RefreshBackend(ctx, secret.BackendDB)
		}
		l.valuesGen = values
	}
	now := l.now()
	st := l.cur.Load()
	if gen == st.snap.Generation {
		l.cur.Store(&liveState{snap: st.snap, confirmed: now})
		return nil
	}
	snap, err := l.read(ctx)
	if err != nil {
		return err
	}
	l.cur.Store(&liveState{snap: snap, confirmed: now})
	select {
	case l.changed <- struct{}{}:
	default:
	}
	l.log.Info("integrations registry changed", "generation", snap.Generation, "revision", snap.Revision)
	return nil
}

// Run polls the registry once a second until ctx ends.
func (l *Live) Run(ctx context.Context) {
	t := time.NewTicker(PollPeriod)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := l.Sync(pctx)
		cancel()
		if err != nil && !failing && ctx.Err() == nil {
			l.log.Warn("integrations registry is not confirmed: functions with side effects wait", "err", err)
		}
		failing = err != nil
	}
}

// SetClock replaces the clock, for tests.
func (l *Live) SetClock(now func() time.Time) { l.now = now }
