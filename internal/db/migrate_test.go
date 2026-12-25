package db_test

import (
	"database/sql"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/migrations"
)

func provider(t *testing.T, pool *pgxpool.Pool) *goose.Provider {
	t.Helper()
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := db.NewProvider(sqlDB, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The retention indexes build on a database with data and roll back.
func TestRetentionMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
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
	oldAgent(t, pool)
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
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 10); err != nil { // the retention and journal indexes are built again, by three cores at once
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

// Runs recorded before the journal: old steps read as closed stages, the summary columns of runs
// are filled from usage, envelope and waits, a second fill keeps what is filled, and an index a
// killed build left invalid is built again.
func TestJournalMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	oldAgent(t, pool)
	const (
		full = "00000000-0000-0000-0000-00000000000a" // usage with every key, two waits
		open = "00000000-0000-0000-0000-00000000000b" // empty usage, the approval still open
	)
	exec(`INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, usage, received_at, updated_at)
		SELECT $1::uuid, v.id, 'a', 's', 'c',
		       '{"trigger": {"type": "message"}, "shadow": true}', 'done',
		       '{"input_tokens": 10, "output_tokens": 5, "cached_tokens": 2, "reasoning_tokens": 1, "tool_calls": 3,
		         "tool_errors": 1, "cost": 0.5, "cost_unknown": true, "model": "m", "provider": "p", "finish_reason": "stop"}',
		       now(), '2026-01-02 03:04:05+00'
		FROM agent_versions v`, full)
	exec(`INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT $1::uuid, v.id, 'a', 's', 'c', '{}', 'approving', now() FROM agent_versions v`, open)
	// more runs than one batch of the fill
	exec(`INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, usage, received_at)
		SELECT gen_random_uuid(), v.id, 'a', 's', 'c', '{}', 'done', '{"input_tokens": 7}', now()
		FROM agent_versions v, generate_series(1, 10050)`)
	exec(`INSERT INTO run_steps (run_id, state, attempt, outcome, started_at) VALUES ($1, 'modeling', 1, 'responding', now())`, full)
	exec(`INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state, resolved_at, created_at) VALUES
		(gen_random_uuid(), $1, 'approval', now(), 'cancel', 'approved', '2026-01-01 00:00:01.5+00', '2026-01-01 00:00:00+00'),
		(gen_random_uuid(), $1, 'answer', now(), 'cancel', 'answered', '2026-01-01 00:00:09+00', '2026-01-01 00:00:00+00')`, full)
	exec(`INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state) VALUES (gen_random_uuid(), $1, 'approval', now(), 'cancel', 'open')`, open)

	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var kind, status string
	if err := pool.QueryRow(ctx, `SELECT kind, status FROM run_steps WHERE run_id = $1`, full).Scan(&kind, &status); err != nil {
		t.Fatal(err)
	}
	if kind != "stage" || status != "ok" {
		t.Fatalf("old step: kind %q, status %q", kind, status)
	}
	type summary struct {
		in, out, cached, reasoning, waitMS int64
		toolCalls, toolErrors              int
		cost                               float64
		costUnknown, shadow, legacy, set   bool
		model, provider, finish, trigger   string
		changed                            sql.NullTime
	}
	read := func(id string) summary {
		t.Helper()
		var s summary
		err := pool.QueryRow(ctx, `
			SELECT tokens_in, tokens_out, tokens_cached, tokens_reasoning, wait_ms, tool_calls, tool_errors, cost,
			       cost_unknown, shadow, steps IS NULL, state_changed_at IS NOT NULL, model, provider, finish_reason,
			       trigger_type, state_changed_at
			FROM runs WHERE id = $1`, id).Scan(&s.in, &s.out, &s.cached, &s.reasoning, &s.waitMS, &s.toolCalls, &s.toolErrors,
			&s.cost, &s.costUnknown, &s.shadow, &s.legacy, &s.set, &s.model, &s.provider, &s.finish, &s.trigger, &s.changed)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	got := read(full)
	want := summary{in: 10, out: 5, cached: 2, reasoning: 1, waitMS: 1500, toolCalls: 3, toolErrors: 1, cost: 0.5,
		costUnknown: true, shadow: true, legacy: true, set: true, model: "m", provider: "p", finish: "stop", trigger: "message"}
	want.changed = got.changed
	if got != want {
		t.Fatalf("filled run:\n got %+v\nwant %+v", got, want)
	}
	if got.changed.Time.UTC().Format("2006-01-02 15:04:05") != "2026-01-02 03:04:05" {
		t.Fatalf("state_changed_at %v, want updated_at", got.changed.Time)
	}
	if s := read(open); s.waitMS != 0 || !s.set || s.in != 0 || s.trigger != "" || s.shadow || !s.legacy {
		t.Fatalf("run with an open approval: %+v", s)
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM runs WHERE tokens_in = 7 AND state_changed_at IS NOT NULL AND steps IS NULL`); n != 10050 {
		t.Fatalf("filled %d runs of 10050", n)
	}

	if _, err := p.DownTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// a second fill: Down of 00013 keeps the columns; the filled rows stay as they are
	if _, err := p.DownTo(ctx, 12); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE waits SET state = 'approved', resolved_at = created_at + interval '2 seconds' WHERE run_id = $1`, open)
	exec(`UPDATE runs SET tokens_in = 999 WHERE id = $1`, full)
	exec(`UPDATE runs SET state_changed_at = NULL, tokens_in = 0 WHERE id NOT IN ($1, $2)`, full, open)
	if _, err := p.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM runs WHERE tokens_in = 7 AND state_changed_at IS NOT NULL`); n != 10050 {
		t.Fatalf("filled again %d runs of 10050", n)
	}
	if s := read(full); s.in != 999 {
		t.Fatalf("filled run overwritten: tokens_in %d", s.in)
	}
	if s := read(open); s.waitMS != 0 {
		t.Fatalf("the approval resolved after the fill counted twice: wait_ms %d", s.waitMS)
	}

	// an index a killed build left invalid is dropped and built again
	exec(`CREATE INDEX runs_updated_idx ON runs (updated_at)`)
	exec(`UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'runs_updated_idx'::regclass`)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM pg_index WHERE NOT indisvalid`); n != 0 {
		t.Fatalf("%d invalid indexes after up", n)
	}
	// the covering index of 00014 is swapped for the one with results by 00017, and that one for the
	// one with the organization first by 00052
	if n := count(`SELECT count(*) FROM pg_indexes WHERE indexname IN ('runs_org_journal_idx', 'runs_updated_idx', 'runs_open_idx',
		'run_steps_one_running_idx', 'journal_events_run_idx', 'journal_events_at_idx')`); n != 6 {
		t.Fatalf("%d journal indexes of 6", n)
	}
}

// The bodies tables come and go with their migration; a body goes with its step.
func TestBodiesMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	tables := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename IN ('run_step_bodies', 'run_instructions')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if tables() != 2 {
		t.Fatal("no bodies tables after migrate")
	}
	if _, err := p.DownTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	if tables() != 0 {
		t.Fatal("bodies tables left after down")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "a", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT gen_random_uuid(), v.id, 'a', 's', 'c', '{}', 'done', now() FROM agent_versions v RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := pool.QueryRow(ctx, `INSERT INTO run_steps (run_id, state, attempt, outcome, started_at, has_body)
		VALUES ($1, 'modeling', 1, 'done', now(), true) RETURNING seq`, id).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO run_step_bodies (run_id, seq, input, output) VALUES ($1, $2, '[]', '{}')`, id, seq); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM run_steps WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM run_step_bodies`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("body left after its step: %d %v", n, err)
	}
}

// The results of runs: their table and columns, and the covering index of the journal swapped for one
// with the columns of results; Down brings the old index back.
func TestOutcomesMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	valid := func(name string) int {
		return count(`SELECT count(*) FROM pg_index WHERE indexrelid = to_regclass('` + name + `') AND indisvalid`)
	}
	cols := `SELECT count(*) FROM information_schema.columns WHERE table_name = 'runs'
		AND column_name IN ('outcomes_declared', 'outcome_id', 'outcome_polarity', 'outcome_source', 'outcome_at', 'eff_polarity')`
	if count(cols) != 6 || count(`SELECT count(*) FROM pg_tables WHERE tablename = 'run_outcomes'`) != 1 {
		t.Fatal("no columns or table of results after migrate")
	}
	if valid("runs_org_journal_idx") != 1 || count(`SELECT count(*) FROM pg_indexes WHERE indexname IN ('runs_journal_idx', 'runs_journal_v2_idx')`) != 0 {
		t.Fatal("the covering index is not swapped")
	}
	if _, err := p.DownTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	if valid("runs_journal_idx") != 1 || count(`SELECT count(*) FROM pg_indexes WHERE indexname = 'runs_journal_v2_idx'`) != 0 || count(cols) != 0 {
		t.Fatal("down does not bring the old index and schema back")
	}
	// a build killed half way leaves an invalid index: the next run drops and builds it again
	if _, err := pool.Exec(ctx, `ALTER TABLE runs ADD COLUMN outcomes_declared boolean NOT NULL DEFAULT false, ADD COLUMN outcome_id text,
		ADD COLUMN outcome_polarity text, ADD COLUMN outcome_source text, ADD COLUMN eff_polarity text`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE INDEX runs_journal_v2_idx ON runs (received_at)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'runs_journal_v2_idx'::regclass`); err != nil {
		t.Skip("cannot mark an index invalid here:", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE runs DROP COLUMN outcomes_declared, DROP COLUMN outcome_id, DROP COLUMN outcome_polarity,
		DROP COLUMN outcome_source, DROP COLUMN eff_polarity`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	// 00017 builds it again and 00052 swaps it for the one with the organization
	if valid("runs_org_journal_idx") != 1 || count(`SELECT count(*) FROM pg_indexes WHERE indexname = 'runs_journal_v2_idx'`) != 0 {
		t.Fatal("the invalid index is not built again")
	}
}

// What the model said the result was: a column of runs, gone after Down.
func TestOutcomeSaidMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	col := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'runs' AND column_name = 'outcome_said'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if col() != 1 {
		t.Fatal("no outcome_said after migrate")
	}
	if _, err := p.DownTo(ctx, 18); err != nil {
		t.Fatal(err)
	}
	if col() != 0 {
		t.Fatal("outcome_said left after down")
	}
}

// Ratings of answers: their table, gone after Down.
func TestRatingsMigration(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	table := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename = 'run_ratings'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if table() != 1 {
		t.Fatal("no run_ratings after migrate")
	}
	if _, err := p.DownTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	if table() != 0 {
		t.Fatal("run_ratings left after down")
	}
}

// R15: a core of the version before 005 starts over a base with the registry tables: goose leaves
// versions above its own alone. The migration of 005 also rolls back and forward.
func TestIntegrationsMigrationRollback(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	old := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "00021_") {
			continue
		}
		b, err := fs.ReadFile(migrations.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		old[e.Name()] = &fstest.MapFile{Data: b}
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := db.NewProvider(sqlDB, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("the previous core over a base with 00021: %v", err)
	}
	cur := provider(t, pool)
	if _, err := cur.DownTo(ctx, 20); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := cur.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// oldAgent writes agent a with one version on a schema before 00029 (a text owner, no accounts):
// registry.Apply speaks the current schema only.
func oldAgent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(tenant.Background(), `
		INSERT INTO agents (name, team, owner) VALUES ('a', 't', 'o');
		INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), 'a', '1.0.0', 's', 'd', '{}', now())`); err != nil {
		t.Fatal(err)
	}
}

// 00029 gives the agents before it to the service account and keys a delivery by its agent.
func TestMigrateAgentOwner(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 28); err != nil {
		t.Fatal(err)
	}
	oldAgent(t, pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT '00000000-0000-0000-0000-0000000000c1', v.id, 'a', 's', 'c', '{}', 'done', now() FROM agent_versions v;
		INSERT INTO deliveries (source, delivery_id, run_id) VALUES ('raw:', 'd1', '00000000-0000-0000-0000-0000000000c1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var owner, agent string
	if err := pool.QueryRow(ctx, `SELECT o.username, d.agent FROM agents a JOIN accounts o ON o.id = a.owner_id, deliveries d
		WHERE a.name = 'a' AND d.delivery_id = 'd1'`).Scan(&owner, &agent); err != nil {
		t.Fatal(err)
	}
	if owner != "platform" || agent != "a" {
		t.Fatalf("owner %q, delivery agent %q", owner, agent)
	}
	if _, err := p.DownTo(ctx, 28); err != nil {
		t.Fatal(err)
	}
	var text string
	_ = pool.QueryRow(ctx, `SELECT owner FROM agents WHERE name = 'a'`).Scan(&text)
	if text != "platform" {
		t.Fatalf("down: owner %q", text)
	}
}

// 00032 sows grants from what runs now: live to an active connection, shadow to one in shadow with a
// shadow channel, nothing to one in shadow without a channel, each on the surface of the current
// version with reply_redirect; the builder of the example is granted and is within its grant.
func TestMigrateConnectionLive(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 31); err != nil {
		t.Fatal(err)
	}
	pkg := `{"scenarios": {"s": {"name": "s", "triggers": [{"type": "event", "source": "e"}]}},
		"connections": {
			"live":  {"name": "live", "scenarios": ["s"], "status": "active", "triggers": {"e": {}}},
			"quiet": {"name": "quiet", "scenarios": ["s"], "status": "shadow", "channels": {"shadow": "sh"}, "triggers": {"e": {}}},
			"dark":  {"name": "dark", "scenarios": ["s"], "status": "shadow", "triggers": {"e": {}}}}}`
	if _, err := pool.Exec(ctx, `INSERT INTO agents (name, team, owner_id) SELECT 'a', 't', id FROM accounts WHERE subject = 'platform'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), 'a', '1.0.0', 'x', 'x', $1, now())`, pkg); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT connection, mode, reply_redirect FROM connection_live WHERE agent = 'a' ORDER BY connection`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var c, m string
		var redirect bool
		if err := rows.Scan(&c, &m, &redirect); err != nil {
			t.Fatal(err)
		}
		if !redirect {
			t.Errorf("%s: a sown grant keeps the reply of the launches", c)
		}
		got = append(got, c+":"+m)
	}
	rows.Close()
	if strings.Join(got, ",") != "live:live,quiet:shadow" {
		t.Fatalf("grants %v", got)
	}
	for c, want := range map[string]string{"live": "active", "quiet": "shadow", "dark": "ungranted"} {
		cv, err := run.ConnectionVersion(ctx, pool, "a", c)
		if err != nil || cv.Mode != want || len(cv.Pending) != 0 {
			t.Errorf("%s after the migration: %s %v %v, want %s", c, cv.Mode, cv.Pending, err, want)
		}
	}
}

// 00035 gives agents an alias and a colour, unique aliases in any case, and goes down and up again.
func TestMigrateAgentSettings(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	testdb.Agent(t, pool, "a", testdb.Service(t, pool))
	testdb.Agent(t, pool, "b", testdb.Service(t, pool))
	if _, err := pool.Exec(ctx, `UPDATE agents SET alias = 'Reviewer', color = 'violet' WHERE name = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET alias = 'REVIEWER' WHERE name = 'b'`); err == nil || !strings.Contains(err.Error(), "agents_alias_idx") {
		t.Fatalf("an alias taken in another case: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET alias = repeat('x', 41) WHERE name = 'b'`); err == nil {
		t.Fatal("an alias of 41 characters")
	}
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 34); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var alias string
	if err := pool.QueryRow(ctx, `SELECT alias FROM agents WHERE name = 'a'`).Scan(&alias); err != nil || alias != "" {
		t.Fatalf("after down and up: %q %v", alias, err)
	}
}

// 00036 keeps the files of a version, gone with the version, and goes down and up again.
func TestMigrateVersionFiles(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "a", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_version_files (version_id, path, content, size, sha256)
		SELECT id, 'agent.yml', 'kind: Agent', 11, 'x' FROM agent_versions WHERE agent = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_version_files (version_id, path, content, size, sha256)
		SELECT id, '', '', 0, 'x' FROM agent_versions WHERE agent = 'a'`); err == nil {
		t.Fatal("an empty path")
	}
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 35); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// 00037 keeps with each version what it changed against the version before it with files, fills the
// versions from before it, and goes down and up again.
func TestMigrateVersionChanges(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 36); err != nil {
		t.Fatalf("down: %v", err)
	}
	files := map[string][][2]string{
		"1.0.0": {{"agent.yml", "a"}, {"old.md", "o"}},
		"1.1.0": {{"agent.yml", "b"}, {"new.md", "n"}},
		"1.2.0": nil,
		"1.3.0": {{"agent.yml", "b"}, {"new.md", "n"}, {"a.md", "x"}},
	}
	testdb.Agent(t, pool, "a", testdb.Service(t, pool))
	for i, v := range []string{"1.0.0", "1.1.0", "1.2.0", "1.3.0"} {
		if _, err := pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, created_at)
			VALUES (gen_random_uuid(), 'a', $1, 's', $1, '{}', now() + make_interval(secs => $2))`, v, i); err != nil {
			t.Fatal(err)
		}
		for _, f := range files[v] {
			if _, err := pool.Exec(ctx, `INSERT INTO agent_version_files (version_id, path, content, size, sha256)
				SELECT id, $2, '', 0, $3 FROM agent_versions WHERE agent = 'a' AND version = $1`, v, f[0], f[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	want := map[string]string{
		"1.0.0": `true []`,
		"1.1.0": `true [{"path": "agent.yml", "status": "M"}, {"path": "new.md", "status": "A"}, {"path": "old.md", "status": "D"}]`,
		"1.2.0": `false []`,
		"1.3.0": `true [{"path": "a.md", "status": "A"}]`,
	}
	for v, w := range want {
		var has bool
		var changed string
		if err := pool.QueryRow(ctx, `SELECT has_files, changed::text FROM agent_versions WHERE agent = 'a' AND version = $1`, v).Scan(&has, &changed); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%v %s", has, changed); got != w {
			t.Errorf("%s: %s, want %s", v, got, w)
		}
	}
	if _, err := p.DownTo(ctx, 36); err != nil {
		t.Fatalf("down again: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// 00040 (spec 021): the data of an installation before organizations belong to the default one;
// every account is its member, an account made later joins it, an agent written without org_id lands
// in it; down drops it all.
func TestMigrateOrganizations(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 39); err != nil {
		t.Fatalf("down: %v", err)
	}
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	testdb.Agent(t, pool, "a", alice)
	testdb.Agent(t, pool, "b", testdb.Service(t, pool))
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	const def = "00000000-0000-0000-0000-000000000001"
	var agents, outside, members, accounts int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE org_id = $1), count(*) FILTER (WHERE org_id <> $1) FROM agents`, def).
		Scan(&agents, &outside); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM organization_members WHERE org_id = $1), (SELECT count(*) FROM accounts)`, def).
		Scan(&members, &accounts); err != nil {
		t.Fatal(err)
	}
	if agents != 2 || outside != 0 || members != accounts {
		t.Fatalf("agents in the default organization %d, outside %d, members %d of %d accounts", agents, outside, members, accounts)
	}
	// later: an account joins by itself, an agent without org_id lands in the default organization
	bob := testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	testdb.Agent(t, pool, "c", bob)
	var joined, landed bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organization_members WHERE account_id = $1 AND org_id = $2),
		EXISTS (SELECT 1 FROM agents WHERE name = 'c' AND org_id = $2)`, bob, def).Scan(&joined, &landed); err != nil {
		t.Fatal(err)
	}
	if !joined || !landed {
		t.Fatalf("a new account joined %v, a new agent landed %v", joined, landed)
	}
	if _, err := p.DownTo(ctx, 39); err != nil {
		t.Fatalf("down: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('organizations') IS NULL AND NOT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'agents' AND column_name = 'org_id')`).Scan(&gone); err != nil || !gone {
		t.Fatalf("down left organizations: %v %v", gone, err)
	}
}

// 00055: the rows of audit move to audit_log – an action of the default organization, a login and an
// account of the installation; a person keeps the account, not the name; a token keeps its name; the
// details lose the keys of a person. Down brings audit back.
func TestMigrateAuditLog(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 54); err != nil {
		t.Fatalf("down: %v", err)
	}
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	if _, err := pool.Exec(ctx, `INSERT INTO audit (actor, actor_account, action, target, details) VALUES
		('alice', $1, 'agent.settings', 'a', '{"alias": "A", "email": "alice@example.com", "name": "Alice",
		  "admin": {"username": "alice", "id": 1}, "members": [{"display_name": "Alice", "role": "owner"}]}'),
		('ops', NULL, 'account.platform', $1::text, '{"granted": true}'),
		('alice', $1, 'auth.login', '', '{"username": "alice"}')`, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	type row struct {
		org             *string
		kind, token     string
		account         *string
		details, action string
	}
	rows, err := pool.Query(tenant.System(ctx, tenant.Installation), `SELECT org_id::text, actor_kind, actor_token, actor_account::text, details::text, action
		FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.org, &x.kind, &x.token, &x.account, &x.details, &x.action)
	})
	if err != nil || len(got) != 3 {
		t.Fatalf("rows %v %v", got, err)
	}
	if g := got[0]; g.org == nil || *g.org != tenant.DefaultOrg.String() || g.kind != "person" || g.token != "" || g.account == nil ||
		*g.account != alice.String() || g.details != `{"admin": {"id": 1}, "alias": "A", "members": [{"role": "owner"}]}` {
		t.Fatalf("an action of a person: %+v", g)
	}
	if g := got[1]; g.org != nil || g.kind != "token" || g.token != "ops" || g.account != nil {
		t.Fatalf("an account changed by a token: %+v", g)
	}
	if g := got[2]; g.org != nil || g.details != `{}` {
		t.Fatalf("a login: %+v", g)
	}
	if _, err := p.DownTo(ctx, 54); err != nil {
		t.Fatalf("down again: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit WHERE actor_account = $1`, alice).Scan(&n); err != nil || n != 2 {
		t.Fatalf("audit after down: %d %v", n, err)
	}
}

// 00057 keys an object and a delivery by the connection too: a delivery takes the connection of its
// run; after it one key and one delivery are in two connections; down refuses while they are.
func TestMigrateObjectKeyConnection(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 56); err != nil {
		t.Fatalf("down: %v", err)
	}
	testdb.Agent(t, pool, "a", testdb.Service(t, pool))
	if _, err := pool.Exec(ctx, `
		INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
		VALUES (gen_random_uuid(), 'a', '1.0.0', 's', 'd', '{}', now());
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at)
		SELECT '00000000-0000-0000-0000-0000000000c1', v.id, 'a', 's', 'c', '{}', 'done', now() FROM agent_versions v;
		INSERT INTO deliveries (agent, source, delivery_id, run_id) VALUES ('a', 'raw:', 'd1', '00000000-0000-0000-0000-0000000000c1');
		INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT gen_random_uuid(), 'a', 'c', 'DOC-1', v.id, 'alice' FROM agent_versions v`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	var conn string
	if err := pool.QueryRow(ctx, `SELECT connection FROM deliveries WHERE delivery_id = 'd1'`).Scan(&conn); err != nil || conn != "c" {
		t.Fatalf("delivery connection %q %v", conn, err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO deliveries (agent, connection, source, delivery_id, run_id) VALUES ('a', 'd', 'raw:', 'd1', '00000000-0000-0000-0000-0000000000c1');
		INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT gen_random_uuid(), 'a', 'd', 'DOC-1', v.id, 'alice' FROM agent_versions v`); err != nil {
		t.Fatalf("the same key and delivery in another connection: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT gen_random_uuid(), 'a', 'd', 'DOC-1', v.id, 'alice' FROM agent_versions v`); err == nil {
		t.Fatal("a key twice in one connection")
	}
	if _, err := p.DownTo(ctx, 56); err == nil || !strings.Contains(err.Error(), "two connections") {
		t.Fatalf("down with a key in two connections: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM objects WHERE connection = 'd'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 56); err == nil || !strings.Contains(err.Error(), "delivery") {
		t.Fatalf("down with a delivery in two connections: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM deliveries WHERE connection = 'd'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 56); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// 00078 closes the agents of people and leaves those of the service account, the shared ones and those that named who may
// talk as they were; a new
// agent is closed. Down opens the closed ones.
func TestMigrateAgentClosed(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 77); err != nil {
		t.Fatalf("down: %v", err)
	}
	alice := testdb.Account(t, pool, "https://idp.example", "alice", "alice")
	testdb.Agent(t, pool, "hers", alice)
	testdb.Agent(t, pool, "shared", alice)
	testdb.Agent(t, pool, "service", testdb.Service(t, pool))
	for name, chat := range map[string]string{"hers": `{"receiver": "web"}`, "named": `{"receiver": "web", "users": ["bob"]}`, "channel": `{"users": ["bob"]}`} {
		testdb.Agent(t, pool, name, alice)
		if _, err := pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at)
			VALUES (gen_random_uuid(), $1, '1.0.0', 's', $1, jsonb_build_object('connections', jsonb_build_object('c', jsonb_build_object('triggers',
				jsonb_build_object('chat', $2::jsonb)))), now())`, name, chat); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET visible_to = 'installation' WHERE name = 'shared'`); err != nil {
		t.Fatal(err)
	}
	see := func(when string, want map[string]string) {
		t.Helper()
		for name, to := range want {
			var got string
			if err := pool.QueryRow(ctx, `SELECT visible_to FROM agents WHERE name = $1`, name).Scan(&got); err != nil || got != to {
				t.Fatalf("%s: %s is seen by %q, want %q (%v)", when, name, got, to, err)
			}
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	testdb.Agent(t, pool, "new", alice)
	see("up", map[string]string{"hers": "owner", "named": "org", "channel": "owner", "shared": "installation", "service": "org", "new": "owner"})
	if _, err := p.DownTo(ctx, 77); err != nil {
		t.Fatalf("down: %v", err)
	}
	see("down", map[string]string{"hers": "org", "shared": "installation", "service": "org", "new": "org"})
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// 00079 erases the keys of people who are no members any more, and of nobody else.
func TestMigrateLeaverKeys(t *testing.T) {
	_, pool := testdb.NewOwned(t)
	ctx := tenant.Background()
	p := provider(t, pool)
	if _, err := p.DownTo(ctx, 78); err != nil {
		t.Fatal(err)
	}
	gone, here := testdb.Account(t, pool, "https://idp.example", "sub-gone", "gone"), testdb.Account(t, pool, "https://idp.example", "sub-here", "here")
	service := testdb.Service(t, pool)
	if _, err := pool.Exec(ctx, `DELETE FROM organization_members WHERE account_id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member') ON CONFLICT DO NOTHING`, tenant.DefaultOrg, here); err != nil {
		t.Fatal(err)
	}
	value := func(name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO secret_values (name, key_id, nonce, ciphertext, set_by, org_id) VALUES ($1, 'k', '\x00', '\x00', 'test', $2)`, name, tenant.DefaultOrg); err != nil {
			t.Fatal(err)
		}
	}
	for agent, owner := range map[string]uuid.UUID{"of-gone": gone, "of-here": here, "of-service": service, "": gone} {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO system_connections (org_id, agent, object_id, system, owner_account, secrets, state, functions, set_by)
			VALUES ($1, $2, CASE WHEN $2 = '' THEN gen_random_uuid() END, 'tracker', $3, '{key}', 'ok', '{"get_issue": {}}', $3) RETURNING id::text`, tenant.DefaultOrg, agent, owner).Scan(&id); err != nil {
			t.Fatal(err)
		}
		value("sys-" + id + "-1-key")
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT string_agg(agent || ' ' || state || ' ' || check_reason || ' ' || (functions <> '{}') || ' ' ||
		EXISTS (SELECT 1 FROM secret_values v WHERE v.name LIKE 'sys-' || c.id || '-%'), ', ' ORDER BY agent) FROM system_connections c`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "of-gone revoked owner_left false false, of-here ok  true true, of-service ok  true true"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM secret_values`).Scan(&left); err != nil || left != 2 {
		t.Errorf("%d values left, want 2: %v", left, err)
	}
}
