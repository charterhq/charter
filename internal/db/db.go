// Package db opens the core database and applies schema migrations.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/migrations"
)

// ErrNoOrganization is a query without the organization of its work, refused in the strict mode
// (CHARTER_TENANT_STRICT=1, tests and CI): outside it the database takes the only organization.
var ErrNoOrganization = errors.New("charter: no organization in context")

// unlabeled counts the connections handed to work without a label: in the strict mode each would
// have failed.
var unlabeled atomic.Int64

// Unlabeled is how many times a connection went to work without the organization of the work.
func Unlabeled() int64 { return unlabeled.Load() }

// Open connects to PostgreSQL and checks the connection. The pool has at least atLeast connections
// unless the URL sets pool_max_conns; 0 keeps the default of pgxpool. A connection carries the
// organization of the context of its work (Label).
func Open(ctx context.Context, url string, atLeast int) (*pgxpool.Pool, error) {
	return new(Link).Open(ctx, url, atLeast)
}

// Open is Open over the link.
func (l *Link) Open(ctx context.Context, url string, atLeast int) (*pgxpool.Pool, error) {
	cfg, err := l.config(url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if !strings.Contains(url, "pool_max_conns") && int32(atLeast) > cfg.MaxConns {
		cfg.MaxConns = int32(atLeast)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := pool.Ping(tenant.Infra(ctx)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// OpenSmall is a pool of n connections apart from the main one, for work that must not wait for the steps.
func (l *Link) OpenSmall(ctx context.Context, url string, n int32) (*pgxpool.Pool, error) {
	cfg, err := l.config(url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	cfg.MaxConns, cfg.MinConns = n, min(cfg.MinConns, n)
	cfg.MaxConnLifetime = 365 * 24 * time.Hour // one given up may not be had again when the server is full
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return pool, nil
}

// letGo has the server end a session of a core that is gone: without a word the host may be off, or the process
// asleep in the middle of a transaction, and its locks would stand for hours in the way of whoever takes its work
// over. Set in the session: a pooler refuses parameters it does not know at the start of a connection.
func letGo(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', '30s', false), set_config('tcp_keepalives_idle', '10', false),
		set_config('tcp_keepalives_interval', '5', false), set_config('tcp_keepalives_count', '3', false)`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return fmt.Errorf("set up the connection: %w", err)
	}
	return nil
}

// OpenJournal is the pool the screen of the journal reads through: up to 4 connections, so reading
// the journal never takes connections from runs. Each read sets its own statement timeout.
func OpenJournal(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return new(Link).OpenJournal(ctx, url)
}

// OpenJournal is OpenJournal over the link.
func (l *Link) OpenJournal(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := l.config(url)
	if err != nil {
		return nil, fmt.Errorf("open journal pool: %w", err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open journal pool: %w", err)
	}
	return pool, nil
}

// labelKey keeps on a connection the label it carries now: the pool sets it again only when the
// work of the next query has another one.
const labelKey = "charter.label"

type setting struct{ org, mode string }

// Label makes the pool of cfg set the organization of the context of a query on its connection
// (tenant.With, tenant.System) before handing it out: one set_config when the label differs from the
// one the connection carries, nothing when it is the same. A context without a label clears it, and
// the database then takes the only organization; CHARTER_TENANT_STRICT=1 refuses it instead.
func Label(cfg *pgxpool.Config) {
	strict := os.Getenv("CHARTER_TENANT_STRICT") == "1"
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		l, ok := tenant.From(ctx)
		if ok && l.Keep() {
			return true, nil
		}
		if !ok {
			unlabeled.Add(1)
			if strict {
				return true, ErrNoOrganization
			}
		}
		want := setting{}
		switch {
		case l.System:
			want.mode = "system"
		case ok:
			want.org = l.Org.String()
		}
		data := conn.PgConn().CustomData()
		if cur, _ := data[labelKey].(setting); cur == want {
			return true, nil
		}
		// the simple protocol: one round trip, no statement to prepare
		if _, err := conn.Exec(ctx, `SELECT set_config('charter.org', $1, false), set_config('charter.mode', $2, false)`,
			pgx.QueryExecModeSimpleProtocol, want.org, want.mode); err != nil {
			return false, fmt.Errorf("label the connection: %w", err)
		}
		data[labelKey] = want
		return true, nil
	}
}

// Unlabel is a copy of the config of pool without the label of connections: the pool of the queue,
// whose tables belong to no organization.
func Unlabel(pool *pgxpool.Pool) *pgxpool.Config {
	cfg := pool.Config().Copy()
	cfg.PrepareConn = nil
	return cfg
}

// Migrate brings the schema up for a command that is no core at work: Enter without a row of its own.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error { return Enter(ctx, pool, nil) }

// up applies the River queue schema and the core schema. It migrates over every organization: its own
// short pool sets charter.mode = 'system' on each connection, and bounds the wait for a lock.
func up(ctx context.Context, pool *pgxpool.Pool) error {
	cfg := Unlabel(pool)
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["charter.mode"] = "system"
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = strconv.FormatInt(lockTimeout.Milliseconds(), 10)
	cfg.MinConns = 0
	owner, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("migration pool: %w", err)
	}
	defer owner.Close()
	migrator, err := rivermigrate.New(riverpgxv5.New(owner), nil)
	if err != nil {
		return fmt.Errorf("river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("river migrate: %w", err)
	}

	sqlDB := stdlib.OpenDBFromPool(owner)
	defer func(d *sql.DB) { _ = d.Close() }(sqlDB)
	provider, err := NewProvider(sqlDB, migrations.FS)
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("core migrate: %w", err)
	}
	return nil
}

// Pending says whether the core schema or the queue has migrations to apply.
func Pending(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	ctx = tenant.Infra(ctx)
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return false, fmt.Errorf("river migrator: %w", err)
	}
	have, err := migrator.ExistingVersions(ctx)
	if err != nil {
		return true, nil // no table of the queue yet
	}
	if len(have) < len(migrator.AllVersions()) {
		return true, nil
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func(d *sql.DB) { _ = d.Close() }(sqlDB)
	provider, err := NewProvider(sqlDB, migrations.FS)
	if err != nil {
		return false, err
	}
	pending, err := provider.HasPending(ctx)
	if err != nil {
		return true, nil // no table of versions yet
	}
	return pending, nil
}

// OwnsSchema says whether the role of pool may migrate: a superuser, the owner of the table of
// versions of the core, or anyone on an empty database (its first migration makes it the owner).
func OwnsSchema(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var owns bool
	err := pool.QueryRow(tenant.Infra(ctx), `
		SELECT (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)
		    OR coalesce((SELECT tableowner = current_user FROM pg_tables
		                 WHERE schemaname = current_schema() AND tablename = 'goose_db_version'), true)`).Scan(&owns)
	return owns, err
}

// Grant gives role app what the core does with the schema the role of pool owns: rows of every table,
// the sequences, the functions charter_* of the policies, and the same for what later migrations
// create. Idempotent: it runs after every migration. Nothing when app is the role of pool.
func Grant(ctx context.Context, pool *pgxpool.Pool, app string) error {
	ctx = tenant.Infra(ctx)
	var owner string
	if err := pool.QueryRow(ctx, `SELECT current_user`).Scan(&owner); err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	if app == "" || app == owner {
		return nil
	}
	rows, err := pool.Query(ctx, `SELECT p.oid::regprocedure::text FROM pg_proc p
		WHERE p.pronamespace = current_schema()::regnamespace AND p.proname LIKE 'charter\_%' ORDER BY 1`)
	if err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	funcs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	role, own := pgx.Identifier{app}.Sanitize(), pgx.Identifier{owner}.Sanitize()
	stmts := []string{
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ` + role,
		`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ` + role,
		`ALTER DEFAULT PRIVILEGES FOR ROLE ` + own + ` IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO ` + role,
		`ALTER DEFAULT PRIVILEGES FOR ROLE ` + own + ` IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO ` + role,
	}
	if len(funcs) > 0 {
		stmts = append(stmts, `GRANT EXECUTE ON FUNCTION `+strings.Join(funcs, ", ")+` TO `+role)
	}
	// ANALYZE after a bulk write (a test, a generator of a stand) is the owner's before PostgreSQL 17;
	// from 17 MAINTAIN lets the role of the core do it, and nothing past the policies
	var version int
	if err := pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	if version >= 170000 {
		stmts = append(stmts, `GRANT MAINTAIN ON ALL TABLES IN SCHEMA public TO `+role,
			`ALTER DEFAULT PRIVILEGES FOR ROLE `+own+` IN SCHEMA public GRANT MAINTAIN ON TABLES TO `+role)
	}
	// the audit log only grows: the role of the core is refused a change outright, not only by the
	// trigger every role meets (spec 022)
	var audit bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('audit_log') IS NOT NULL`).Scan(&audit); err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	if audit {
		stmts = append(stmts, `REVOKE UPDATE, DELETE, TRUNCATE ON audit_log FROM `+role)
	}
	// the role of the core creates nothing in the schema: a function of its own in public would run in
	// the queries of the owner and of the policies
	stmts = append(stmts, `REVOKE CREATE ON SCHEMA public FROM `+role)
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			return fmt.Errorf("grant to %s: %w", app, err)
		}
	}
	var creates bool
	if err := pool.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'CREATE')`, app).Scan(&creates); err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	if creates {
		// through PUBLIC, as before PostgreSQL 15
		if _, err := pool.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM PUBLIC`); err != nil {
			return fmt.Errorf("grant: %s may create in schema public through PUBLIC; revoke it as the owner of the schema: %w", app, err)
		}
	}
	return nil
}

// NewProvider is the goose provider of the core schema: the SQL migrations of fsys and the Go
// migrations, under a session lock. One core migrates at a time: two cores starting together would
// race on CREATE INDEX CONCURRENTLY, and a failed one leaves an invalid index behind.
func NewProvider(sqlDB *sql.DB, fsys fs.FS) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("goose locker: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys,
		goose.WithSessionLocker(locker), goose.WithGoMigrations(migrations.Go...))
	if err != nil {
		return nil, fmt.Errorf("goose provider: %w", err)
	}
	return provider, nil
}
