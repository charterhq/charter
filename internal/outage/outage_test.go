package outage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDown(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false}, {errors.New("no such agent"), false}, {context.Canceled, false}, {&pgconn.PgError{Code: "23505"}, false}, {&pgconn.PgError{Code: "55P03"}, false},
		{&pgconn.PgError{Code: "57P01"}, true}, {&pgconn.PgError{Code: "08006"}, true}, {&pgconn.PgError{Code: "25006"}, true}, {&pgconn.PgError{Code: "53300"}, true},
		{fmt.Errorf("read a run: %w", io.ErrUnexpectedEOF), true}, {errors.New("conn closed"), true}, {ErrReadOnly, true},
	} {
		if got := Down(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestPatiently(t *testing.T) {
	down := &pgconn.PgError{Code: "57P01"}
	n := 0
	if err := Patiently(t.Context(), time.Minute, time.Second, func(context.Context) error {
		if n++; n < 3 {
			return down
		}
		return nil
	}); err != nil || n != 3 {
		t.Errorf("a database that comes back: %d attempts, %v", n, err)
	}
	other := errors.New("no such run")
	n = 0
	if err := Patiently(t.Context(), time.Minute, time.Second, func(context.Context) error { n++; return other }); !errors.Is(err, other) || n != 1 {
		t.Errorf("an error of what was asked is not repeated: %d attempts, %v", n, err)
	}
	if err := Patiently(t.Context(), 0, time.Second, func(context.Context) error { return down }); !errors.Is(err, down) {
		t.Errorf("after the limit: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Patiently(ctx, time.Minute, time.Second, func(context.Context) error { return down }); !errors.Is(err, down) {
		t.Errorf("a work given up: %v", err)
	}
}
