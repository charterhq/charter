package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/migrations"
)

var (
	// ErrSchemaTooNew: a migration removed what this build works with. The database needs a later release.
	ErrSchemaTooNew = errors.New("schema_too_new")
	// ErrCoreTooOld: this build would remove what a core at work still uses. Nothing was changed.
	ErrCoreTooOld = errors.New("core_too_old")
)

const (
	// enterLock is the lock a core holds while it looks at the schema and the other cores, migrates and writes its
	// row: two releases never do that at once. It is not the lock of goose, which another connection takes inside.
	enterLock = 4097083627
	enterPoll = 500 * time.Millisecond
	// enterWait is how long a core waits for another one that migrates.
	enterWait = 15 * time.Minute
)

// How a migration gets its locks while a core of another release works: it waits a little, lets the work through
// and tries again, instead of standing in front of every query of the table.
var (
	lockTimeout = 10 * time.Second
	lockTries   = 10
	lockPause   = 5 * time.Second
)

// Join is what a core does before others may look at the cores: it writes its row (replica.Core.Join).
type Join func(context.Context, *pgx.Conn) error

// Enter checks that this build and the database fit together, migrates and lets the core join, all under one lock.
func Enter(ctx context.Context, pool *pgxpool.Pool, join Join) error {
	return enter(ctx, pool, join, func() error { return retryLocks(ctx, func() error { return up(ctx, pool) }) })
}

// EnterOnly is Enter for a role that may not migrate: the schema is up to date.
func EnterOnly(ctx context.Context, pool *pgxpool.Pool, join Join) error {
	return enter(ctx, pool, join, func() error { return nil })
}

func enter(ctx context.Context, pool *pgxpool.Pool, join Join, migrate func() error) error {
	return enterAs(ctx, pool, join, migrations.Last(), migrations.Oldest, migrate)
}

func enterAs(ctx context.Context, pool *pgxpool.Pool, join Join, last, oldest int64, migrate func() error) error {
	c, err := pool.Acquire(tenant.Infra(ctx))
	if err != nil {
		return fmt.Errorf("lock the schema: %w", err)
	}
	conn := c.Hijack() // the end of the connection is the end of the lock, whatever happens
	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.Close(end)
	}()
	if err := takeLock(ctx, conn); err != nil {
		return err
	}
	if err := fits(ctx, conn, last, oldest); err != nil {
		return err
	}
	if err := migrate(); err != nil {
		return err
	}
	if join == nil {
		return nil
	}
	return join(ctx, conn)
}

// takeLock asks again and again: a query that waits for a lock holds a snapshot, and an index built concurrently waits
// for every snapshot – two cores would wait for each other for ever.
func takeLock(ctx context.Context, conn *pgx.Conn) error {
	for deadline := time.Now().Add(enterWait); ; {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, int64(enterLock)).Scan(&got); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		if got {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("another core has been migrating the database for %s", enterWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(enterPoll):
		}
	}
}

// fits refuses a build that knows less than the database needs, and a migration that removes what a core at work
// still uses.
func fits(ctx context.Context, conn *pgx.Conn, last, oldest int64) error {
	have, err := oldestOf(ctx, conn)
	if err != nil {
		return err
	}
	if last < have {
		return fmt.Errorf("%w: this build knows the migrations up to %d, the database works with builds that know %d: start a later release",
			ErrSchemaTooNew, last, have)
	}
	if oldest <= have {
		return nil // what it removes is gone already
	}
	old, err := replica.Older(ctx, conn, oldest)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		var names []string
		for _, c := range old {
			names = append(names, fmt.Sprintf("%s on %s (version %s, migrations up to %d, seen %s)", c.ID, c.Host, c.Version, c.Schema, c.SeenAt.UTC().Format(time.RFC3339)))
		}
		return fmt.Errorf("%w: this release removes what cores that know less than migration %d use, and they are at work: %s. "+
			"The database is unchanged. Update them to a release in between first, or stop them; one that died counts as gone after %s",
			ErrCoreTooOld, oldest, strings.Join(names, ", "), replica.LostAfter)
	}
	return nil
}

// oldestOf is the last migration a build has to know to work with the database; 0 before the first migration that says so.
func oldestOf(ctx context.Context, conn *pgx.Conn) (int64, error) {
	var there bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('core_schema') IS NOT NULL`).Scan(&there); err != nil || !there {
		return 0, err
	}
	var oldest int64
	if err := conn.QueryRow(ctx, `SELECT oldest FROM core_schema`).Scan(&oldest); err != nil {
		return 0, fmt.Errorf("oldest supported schema: %w", err)
	}
	return oldest, nil
}

// retryLocks runs f again while it does not get a lock in time, or two wait for each other: what it has done is kept or rolled back as a whole.
func retryLocks(ctx context.Context, f func() error) error {
	for try := 1; ; try++ {
		err := f()
		var pg *pgconn.PgError
		if err == nil || !errors.As(err, &pg) || pg.Code != "55P03" && pg.Code != "40P01" { // lock_not_available, deadlock_detected
			return err
		}
		if try == lockTries {
			return fmt.Errorf("a table stayed locked through %d tries: %w", lockTries, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPause):
		}
	}
}
