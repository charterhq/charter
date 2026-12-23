package db_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/migrations"
)

// The number a build refuses by is the number the migrations write.
func TestOldestInDatabase(t *testing.T) {
	pool := testdb.New(t)
	var oldest int64
	if err := pool.QueryRow(tenant.Background(), `SELECT oldest FROM core_schema`).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if oldest != migrations.Oldest {
		t.Fatalf("core_schema.oldest is %d, migrations.Oldest %d: the migration that raises one raises the other", oldest, migrations.Oldest)
	}
	if oldest > migrations.Last() {
		t.Fatalf("oldest %d is after the last migration %d", oldest, migrations.Last())
	}
}

// The schema of the queue changes with River, not with our migrations: an earlier core works with it only as long as
// it is the same.
func TestQueueSchema(t *testing.T) {
	const known = 8
	pool := testdb.New(t)
	m, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	all := m.AllVersions()
	if last := all[len(all)-1].Version; last != known {
		t.Fatalf("River has migration %d, the schema was checked with %d: add a migration that raises core_schema.oldest and "+
			"migrations.Oldest to its own number, then change the number here (CONTRIBUTING.md, Changes of the database)", last, known)
	}
}

func TestEnterRefuses(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	enter := func(last, oldest int64) (migrated bool, err error) {
		err = db.EnterAs(ctx, pool, last, oldest, func() error { migrated = true; return nil })
		return migrated, err
	}
	const next = migrations.Oldest + 100 // a release that removes what this one uses
	exec(`INSERT INTO core_replicas (id, host, version, schema) VALUES ('old-core', 'h', '1.0.0', $1)`, next-1)

	for _, state := range []string{"running", "draining"} {
		exec(`UPDATE core_replicas SET state = $1`, state)
		if migrated, err := enter(next, next); !errors.Is(err, db.ErrCoreTooOld) || migrated || !strings.Contains(err.Error(), "old-core") {
			t.Fatalf("%s: a core that knows less is at work: migrated %v, %v", state, migrated, err)
		}
	}
	// a core that knows enough is no obstacle, one silent for a minute is gone
	if migrated, err := enter(next, next-1); err != nil || !migrated {
		t.Fatalf("the core at work knows enough: %v", err)
	}
	exec(`UPDATE core_replicas SET seen_at = now() - interval '61 seconds'`)
	if migrated, err := enter(next, next); err != nil || !migrated {
		t.Fatalf("the old core is gone: %v", err)
	}

	exec(`UPDATE core_schema SET oldest = $1`, next)
	if migrated, err := enter(next-1, migrations.Oldest); !errors.Is(err, db.ErrSchemaTooNew) || migrated {
		t.Fatalf("a build the database is too new for: migrated %v, %v", migrated, err)
	}
	if _, err := enter(next, next); err != nil {
		t.Fatalf("a build that knows what it needs: %v", err)
	}
	if err := db.EnterOnly(ctx, pool, nil); !errors.Is(err, db.ErrSchemaTooNew) {
		t.Fatalf("a role that does not migrate is checked too: %v", err)
	}
}

// A core writes its row before the next one may look: a release that removes something never misses it.
func TestEnterOneAtATime(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(db.EnterLock)); err != nil {
		t.Fatal(err)
	}
	core := &replica.Core{ID: "new-core", Version: "1.0.0", Schema: migrations.Last(), Pool: pool, Log: slog.New(slog.DiscardHandler)}
	done := make(chan error, 1)
	go func() { done <- db.EnterOnly(ctx, pool, core.Join) }()
	select {
	case err := <-done:
		t.Fatalf("entered while another core holds the lock: %v", err)
	case <-time.After(time.Second):
	}
	if _, err := other.Exec(ctx, `SELECT pg_advisory_unlock($1)`, int64(db.EnterLock)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	cores, err := replica.List(ctx, pool)
	if err != nil || len(cores) != 1 || cores[0].ID != "new-core" {
		t.Fatalf("cores %+v, %v", cores, err)
	}

	// a core told to stop does not wait for the lock
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(db.EnterLock)); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := db.EnterOnly(short, pool, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a cut wait: %v", err)
	}
}

// A table in use: the migration steps back so the core at work goes on, and comes again.
func TestMigrationWaitsForTable(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	defer db.QuickLocks(300*time.Millisecond, 20)()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 71); err != nil { // 00072 adds columns to runs
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE runs IN ROW EXCLUSIVE MODE`); err != nil { // a long write
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- db.Migrate(ctx, pool) }()
	// the queries of the other core get through while the migration tries
	for until := time.Now().Add(1500 * time.Millisecond); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		read, cancel := context.WithTimeout(ctx, time.Second)
		_, err := pool.Exec(read, `SELECT count(*) FROM runs`)
		cancel()
		if err != nil {
			t.Fatalf("a query stands behind the migration: %v", err)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("migrated under a lock: %v", err)
	default:
	}
	_ = tx.Rollback(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v, err := p.GetDBVersion(ctx); err != nil || v != migrations.Last() {
		t.Fatalf("version %d, %v", v, err)
	}

	// a table that stays locked fails the start and says so
	defer db.QuickLocks(100*time.Millisecond, 2)()
	if _, err := p.DownTo(ctx, 71); err != nil {
		t.Fatal(err)
	}
	if tx, err = pool.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE runs IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var pg *pgconn.PgError
	if err := db.Migrate(ctx, pool); !errors.As(err, &pg) || pg.Code != "55P03" || !strings.Contains(err.Error(), "2 tries") {
		t.Fatalf("a table locked for ever: %v", err)
	}
	_ = tx.Rollback(ctx)
}

// An index built concurrently waits for the transactions before it as long as it takes: a bound would leave it invalid.
func TestConcurrentIndexIsPatient(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	defer db.QuickLocks(100*time.Millisecond, 1)()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE journal_events IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(time.Second, func() { _ = tx.Rollback(ctx) })
	start := time.Now()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatal("the build did not wait: the test did not see what it is for")
	}
	var invalid int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE NOT indisvalid`).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("invalid indexes %d: %v", invalid, err)
	}
}
