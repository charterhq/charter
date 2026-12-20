// Package journal reads the journal of runs for the platform: the feed of runs and the detail of a
// run with its steps. It reads through a pool of its own, each read bounded in time, so the screen
// of the journal never takes connections from runs. Not to be confused with driver.Set.Journal, the
// store runs are shipped to.
package journal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/secret"
)

// Errors of a read.
var (
	// ErrUnavailable means the journal did not answer in time: no connection within AcquireTimeout,
	// or the query ran past QueryTimeout.
	ErrUnavailable = errors.New("the journal is busy, try again")
	ErrNotFound    = errors.New("run not found")
	ErrBadLimit    = errors.New("limit is from 1 to 200")
)

// Options tune the reader. Zero values mean the defaults: 2s to get a connection, 10s for a query.
type Options struct {
	// RescueAfter is when a run without progress is stuck (S1b); RetentionDays is how long runs are
	// kept (S2).
	RescueAfter   time.Duration
	RetentionDays int
	// Masker hides the secrets in the run input a context shows (S1c); nil – nothing to hide.
	// MaxBody clips that input as a body is clipped; zero – 256 KiB.
	Masker  *secret.Set
	MaxBody int

	AcquireTimeout time.Duration
	QueryTimeout   time.Duration
	// SearchAcquireTimeout and SearchQueryTimeout bound the search of the command palette, which
	// asks on every key: zero – 300ms each.
	SearchAcquireTimeout time.Duration
	SearchQueryTimeout   time.Duration
}

// Reader reads the journal.
type Reader struct {
	pool *pgxpool.Pool
	opt  Options

	stuckIDs stuckList
	labels   labels
}

// New is a reader over the pool of the journal.
func New(pool *pgxpool.Pool, opt Options) *Reader {
	if opt.AcquireTimeout == 0 {
		opt.AcquireTimeout = 2 * time.Second
	}
	if opt.QueryTimeout == 0 {
		opt.QueryTimeout = 10 * time.Second
	}
	if opt.SearchAcquireTimeout == 0 {
		opt.SearchAcquireTimeout = 300 * time.Millisecond
	}
	if opt.SearchQueryTimeout == 0 {
		opt.SearchQueryTimeout = 300 * time.Millisecond
	}
	if opt.MaxBody == 0 {
		opt.MaxBody = 262144
	}
	if opt.RescueAfter == 0 {
		opt.RescueAfter = 15 * time.Minute // the default of the engine: a step of 10m plus 5m
	}
	return &Reader{pool: pool, opt: opt}
}

// read runs f in a read-only transaction with the statement timeout of the journal.
func (j *Reader) read(ctx context.Context, f func(tx pgx.Tx) error) error {
	return j.readWithin(ctx, j.opt.AcquireTimeout, j.opt.QueryTimeout, f)
}

// readWithin is read with its own times to get a connection and to run the query.
func (j *Reader) readWithin(ctx context.Context, acquire, query time.Duration, f func(tx pgx.Tx) error) error {
	actx, cancel := context.WithTimeout(ctx, acquire)
	conn, err := j.pool.Acquire(actx)
	expired := actx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		if expired {
			return ErrUnavailable
		}
		return err
	}
	defer conn.Release()
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		plans := "auto"
		if custom, _ := ctx.Value(customPlans{}).(bool); custom {
			plans = "force_custom_plan"
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('plan_cache_mode', $2, true)`,
			fmt.Sprintf("%dms", query.Milliseconds()), plans); err != nil {
			return err
		}
		return f(tx)
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "57014" || pgconn.Timeout(err) {
		return ErrUnavailable
	}
	return err
}

// mask hides the secrets of the installation and of the organization of the reader in text.
func (j *Reader) mask(ctx context.Context, text string) string {
	if j.opt.Masker == nil {
		return text
	}
	return j.opt.Masker.In(ctx).String(text)
}
