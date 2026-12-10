// Package testdb creates an isolated, migrated database per test.
package testdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/run"
)

// New skips the test without CHARTER_TEST_DATABASE_URL.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("CHARTER_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("CHARTER_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := db.Open(ctx, base, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("charter_test_%d", rand.Uint64())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := db.Open(ctx, u.String(), run.DefaultWorkers+5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Account makes the account of a person who logged in with issuer and subject.
func Account(t *testing.T, pool *pgxpool.Pool, issuer, subject, username string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, _, err := account.Upsert(ctx, tx, issuer, subject, username, username, username+"@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// Service is the service account of the platform.
func Service(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	id, err := account.Service(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Session opens a session of the account and returns the cookie value that names it.
func Session(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID) string {
	t.Helper()
	cookie := fmt.Sprintf("test-session-%d", rand.Uint64())
	sum := sha256.Sum256([]byte(cookie))
	if _, err := pool.Exec(context.Background(), `INSERT INTO sessions (id, person, subject, account_id, expires_at)
		SELECT $1, username, subject, id, now() + interval '1 hour' FROM accounts WHERE id = $2`,
		hex.EncodeToString(sum[:]), accountID); err != nil {
		t.Fatal(err)
	}
	return cookie
}

// Agent makes an agent of owner without a version (uuid.Nil: the service account); an agent that
// exists keeps its owner.
func Agent(t *testing.T, pool *pgxpool.Pool, name string, owner uuid.UUID) {
	t.Helper()
	var o *uuid.UUID
	if owner != uuid.Nil {
		o = &owner
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO agents (name, team, owner_id)
		VALUES ($1, 't', coalesce($2, (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')))
		ON CONFLICT (name) DO NOTHING`, name, o); err != nil {
		t.Fatal(err)
	}
}
