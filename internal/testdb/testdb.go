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
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/account"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// AppRole is the role tests work under: neither a superuser nor the owner of the schema, so the
// policies of the tables of an organization hold for it as for the core of a pool (spec 022).
const AppRole = "charter_test_app"

// New is a migrated database of its own for the test, under AppRole; it skips the test without
// CHARTER_TEST_DATABASE_URL. AsOwner makes it the pool of the owner instead.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	app, owner := NewOwned(t)
	if os.Getenv(asOwner) == "1" {
		return owner
	}
	return app
}

const (
	asOwner = "CHARTER_TEST_AS_OWNER"
	// templateDB names a database to copy instead of migrating: the tests of an earlier release work so on the
	// schema of this one (.github/neighbor.sh, which puts this file into the tree of that release).
	templateDB = "CHARTER_TEST_TEMPLATE_DB"
)

// AsOwner makes New give the pool of the owner of the schema, which the policies do not hold (a
// superuser): a test of isolation run so proves the conditions of the queries themselves, the first
// line, where under AppRole the policies would hide a forgotten one (spec 022).
func AsOwner(t *testing.T) { t.Setenv(asOwner, "1") }

// NewOwned is New with the pool of the owner of the schema too: what migrations and the tests of
// migrations do (a superuser, the admin of CHARTER_TEST_DATABASE_URL).
func NewOwned(t *testing.T) (app, owner *pgxpool.Pool) {
	t.Helper()
	base := os.Getenv("CHARTER_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("CHARTER_TEST_DATABASE_URL is not set")
	}
	ctx := tenant.Background()
	admin, err := db.Open(ctx, base, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := appRole(ctx, admin); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	name := fmt.Sprintf("charter_test_%d", rand.Uint64())
	template := os.Getenv(templateDB)
	own := template == ""
	if own {
		if template, err = migrated(ctx, admin, base); err != nil {
			admin.Close()
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	owner, err = db.Open(ctx, u.String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(AppRole, AppRole)
	t.Cleanup(func() {
		if app != nil {
			app.Close()
		}
		owner.Close()
		_, _ = admin.Exec(tenant.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
	})
	if own { // else the schema is of another release, as it is
		if err := db.Migrate(ctx, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Grant(ctx, owner, AppRole); err != nil {
		t.Fatal(err)
	}
	if app, err = db.Open(ctx, u.String(), run.DefaultWorkers+5); err != nil {
		t.Fatal(err)
	}
	return app, owner
}

// migrated is a database with the migrations of this tree to copy for a test, made once per cluster: every test
// would spend about a second on them. Its name is the digest of the migrations, so another tree has another one.
func migrated(ctx context.Context, admin *pgxpool.Pool, base string) (string, error) {
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(here), "..", "..", "migrations") // the sources: some migrations are Go
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d\n%s", f.Name(), len(b), b)
	}
	name := "charter_template_" + hex.EncodeToString(h.Sum(nil))[:16]
	c, err := admin.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	// packages of tests start in parallel; a database cannot be made in a transaction, so the lock is of the session
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(hashtext('charter-test-template'))`); err != nil {
		return "", err
	}
	defer func() {
		_, _ = c.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('charter-test-template'))`)
	}()
	var ready bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&ready); err != nil || ready {
		return name, err
	}
	// under another name until it is whole: a run cut on the way leaves no half of it to copy
	making := name + "_making"
	if _, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+making+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := c.Exec(ctx, "CREATE DATABASE "+making); err != nil {
		return "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = "/" + making
	pool, err := db.Open(ctx, u.String(), 0)
	if err != nil {
		return "", err
	}
	err = db.Migrate(ctx, pool)
	pool.Close()
	if err != nil {
		return "", err
	}
	_, err = c.Exec(ctx, "ALTER DATABASE "+making+" RENAME TO "+name)
	return name, err
}

// appRole makes AppRole once per cluster: packages of tests start in parallel, so under a lock.
func appRole(ctx context.Context, admin *pgxpool.Pool) error {
	tx, err := admin.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('charter-test-app-role'))`); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, AppRole).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(ctx, `CREATE ROLE `+AppRole+` LOGIN PASSWORD '`+AppRole+`'`); err != nil {
			return fmt.Errorf("create role %s: %w", AppRole, err)
		}
	}
	return tx.Commit(ctx)
}

// Ctx is a context of work in organization org: what a test that has two organizations passes to the
// code under test.
func Ctx(t *testing.T, org uuid.UUID) context.Context {
	t.Helper()
	return tenant.With(context.Background(), org)
}

// Account makes the account of a person who logged in with issuer and subject.
func Account(t *testing.T, pool *pgxpool.Pool, issuer, subject, username string) uuid.UUID {
	t.Helper()
	ctx := tenant.System(context.Background(), tenant.Login) // as a login does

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
	id, err := account.Service(tenant.Background(), pool)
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
	if _, err := pool.Exec(tenant.Background(), `INSERT INTO sessions (id, person, subject, account_id, expires_at)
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
	if _, err := pool.Exec(tenant.Background(), `INSERT INTO agents (name, team, owner_id)
		VALUES ($1, 't', coalesce($2, (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')))
		ON CONFLICT DO NOTHING`, name, o); err != nil {
		t.Fatal(err)
	}
}

// OpenAgent lets the organization of the agents talk to them, as their owners do in the settings: a new agent is closed.
func OpenAgent(t *testing.T, pool *pgxpool.Pool, names ...string) {
	t.Helper()
	if _, err := pool.Exec(tenant.Background(), `UPDATE agents SET visible_to = 'org' WHERE name = ANY($1) AND visible_to = 'owner'`, names); err != nil {
		t.Fatal(err)
	}
}

// ShareAgent lets every organization of the installation have the agent of the default one.
func ShareAgent(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	if _, err := pool.Exec(tenant.Background(), `UPDATE agents SET visible_to = 'installation' WHERE name = $1`, name); err != nil {
		t.Fatal(err)
	}
}
