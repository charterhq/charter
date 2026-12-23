package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// EnterAs is Enter of a build that knows the migrations up to last and works with cores that know oldest.
func EnterAs(ctx context.Context, pool *pgxpool.Pool, last, oldest int64, migrate func() error) error {
	return enterAs(ctx, pool, nil, last, oldest, migrate)
}

// QuickLocks makes a migration wait for a lock for d, tries times.
func QuickLocks(d time.Duration, tries int) (restore func()) {
	was, wasTries, wasPause := lockTimeout, lockTries, lockPause
	lockTimeout, lockTries, lockPause = d, tries, d
	return func() { lockTimeout, lockTries, lockPause = was, wasTries, wasPause }
}

const EnterLock = enterLock
