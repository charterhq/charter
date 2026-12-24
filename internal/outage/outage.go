// Package outage is how the core works while its database is away: a server restarts, or another becomes the primary.
package outage

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Patience is how long work that is done waits for the database to keep it.
const Patience = 5 * time.Minute

// ErrReadOnly means the server is a standby: it answers and takes no writes.
var ErrReadOnly = errors.New("the database takes no writes: it is a standby")

// Writable asks the database whether it takes writes.
func Writable(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := Primary(ctx, pool)
	return err
}

// Primary asks the database whether it takes writes, and tells one server from another by when it began.
func Primary(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var ro, began string
	if err := pool.QueryRow(ctx, `SELECT current_setting('transaction_read_only'), pg_postmaster_start_time()::text`, pgx.QueryExecModeSimpleProtocol).Scan(&ro, &began); err != nil {
		return "", err
	}
	if ro == "on" {
		return began, ErrReadOnly
	}
	return began, nil
}

// Down says err is of the way to the database and not of what was asked: the server is gone, restarts, is full or
// is no longer the one that writes. The same asked again later may do.
func Down(err error) bool {
	if err == nil {
		return false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "57P01", "57P02", "57P03", "57P05", "25006", "25P03", "53300":
			return true
		}
		return strings.HasPrefix(pg.Code, "08")
	}
	var refused *pgconn.ConnectError
	var netErr *net.OpError
	return errors.Is(err, ErrReadOnly) || errors.As(err, &refused) || errors.As(err, &netErr) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "conn closed")
}

// slowAttempts is how many attempts may run out of their time while nothing says the database is away.
const slowAttempts = 3

// Patiently does f until the database is there to do it, for limit at most: again and again while it is down. Each
// attempt gets a time of its own; a few may run out of it. f may have done its work and lost the answer: it has to
// find that out.
func Patiently(ctx context.Context, limit, attempt time.Duration, f func(ctx context.Context) error) error {
	slow := 0
	for end := time.Now().Add(limit); ; {
		actx, cancel := context.WithTimeout(ctx, attempt)
		err := f(actx)
		late := err != nil && actx.Err() != nil && ctx.Err() == nil
		cancel()
		if late {
			slow++
		}
		if !Down(err) && (!late || slow > slowAttempts) || time.Now().After(end) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
}
