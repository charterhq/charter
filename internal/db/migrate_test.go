package db_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/migrations"
)

// The retention indexes build on a database with data and roll back.
func TestRetentionMigration(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func(d *sql.DB) { _ = d.Close() }(sqlDB)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	index := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE indexname = 'runs_retention_idx'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if index() != 1 {
		t.Fatal("no retention index after migrate")
	}
	if _, err := p.DownTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if index() != 0 {
		t.Fatal("retention index left after down")
	}
	// a database with runs: the indexes build concurrently over existing rows
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "a", Team: "t", Owner: "o"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at, finished_at)
		SELECT gen_random_uuid(), v.id, 'a', 's', 'c', '{}', 'done', now(), now() FROM agent_versions v, generate_series(1, 100)`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if index() != 1 {
		t.Fatal("no retention index after up")
	}
}

// Cores that start together migrate one after another: none fails, every index is valid.
func TestConcurrentMigrate(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func(d *sql.DB) { _ = d.Close() }(sqlDB)
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 10); err != nil { // the retention indexes are built again, by three cores at once
		t.Fatal(err)
	}
	errs := make(chan error, 3)
	for range 3 {
		go func() { errs <- db.Migrate(ctx, pool) }()
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var invalid int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE NOT indisvalid`).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("invalid indexes %d: %v", invalid, err)
	}
}
