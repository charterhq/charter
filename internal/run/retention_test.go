package run_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// finishedRuns makes n finished event runs with an action (a draft, an artifact), a delivery, an
// idempotency key, steps and a journal record, then stops the engine that made them.
func finishedRuns(t *testing.T, pool *pgxpool.Pool, n int) []string {
	t.Helper()
	applyAgent(t, pool, actNow())
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	eng, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, n)
	for i := range ids {
		if ids[i], _, err = eng.Accept(tenant.Background(), "alert-triage", "triage", envelope(fmt.Sprintf("d%d", i), fmt.Sprintf("fp%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		if status := waitDone(t, pool, id); status != run.StatusOK {
			t.Fatalf("status %q", status)
		}
	}
	ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
	defer cancel()
	if err := eng.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	return ids
}

// retainer is an engine that is not started: the test calls Retain itself.
func retainer(t *testing.T, pool *pgxpool.Pool, days int, journal bool, budget time.Duration) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(&stub.Model{})
	if !journal {
		drv.Journal = nil
	}
	cfg := testConfig()
	cfg.RetentionDays, cfg.RetentionBudget = days, budget
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// bodyRetainer is a retainer that also deletes bodies of steps and instructions older than bodyDays.
func bodyRetainer(t *testing.T, pool *pgxpool.Pool, days, bodyDays int) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(&stub.Model{})
	cfg := testConfig()
	cfg.RetentionDays, cfg.BodyRetentionDays = days, bodyDays
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(tenant.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func age(t *testing.T, pool *pgxpool.Pool, days int, ids ...string) {
	t.Helper()
	exec(t, pool, `UPDATE runs SET finished_at = now() - make_interval(days => $2) WHERE id = ANY($1::uuid[])`, ids, days)
}

func exists(t *testing.T, pool *pgxpool.Pool, id string) bool {
	return count(t, pool, `SELECT count(*) FROM runs WHERE id = $1`, id) == 1
}

// refs counts what points at a run.
func refs(t *testing.T, pool *pgxpool.Pool, id string) int {
	n := 0
	for _, table := range []string{"waits", "drafts", "journal_events", "run_ratings", "run_outcomes", "run_step_bodies", "run_steps", "deliveries", "idempotency", "artifacts", "journal_outbox"} {
		n += count(t, pool, `SELECT count(*) FROM `+table+` WHERE run_id = $1`, id)
	}
	return n
}

// Scenario 2.1: old finished runs without an object and a conversation go with everything that
// points at them; runs of an object, of a conversation, young ones, ones with an open wait or an
// object field pointing at them stay.
func TestRetention(t *testing.T) {
	pool := newDB(t)
	ids := finishedRuns(t, pool, 7)
	old, object, conv, field, young, waiting, unshipped := ids[0], ids[1], ids[2], ids[3], ids[4], ids[5], ids[6]
	if refs(t, pool, old) < 6 {
		t.Fatalf("the run has too few references to test: %d", refs(t, pool, old))
	}
	age(t, pool, 100, old, object, conv, field, waiting, unshipped)
	age(t, pool, 10, young)

	objID := uuid.New()
	exec(t, pool, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT $1, agent, connection, 'k', agent_version_id, 'alice' FROM runs WHERE id = $2`, objID, object)
	exec(t, pool, `UPDATE runs SET object_id = $1 WHERE id = $2`, objID, object)
	exec(t, pool, `INSERT INTO conversation_messages (agent, connection, conversation, role, text, run_id)
		VALUES ('alert-triage', 'sre', 'c1', 'user', 'hi', $1)`, conv)
	exec(t, pool, `INSERT INTO object_fields (object_id, path, rev, source, run_id) VALUES ($1, 'work', 1, 'conversation', $2)`, objID, field)
	exec(t, pool, `INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state, resolved_at)
		VALUES ($1, $2, 'answer', now(), 'cancel', 'answered', now())`, uuid.New(), waiting)
	exec(t, pool, `UPDATE journal_outbox SET shipped_at = now()`)
	exec(t, pool, `UPDATE journal_outbox SET shipped_at = NULL WHERE run_id = $1`, unshipped)

	// with ClickHouse a record not shipped yet keeps its run
	deleted, done, err := retainer(t, pool, 90, true, time.Minute).Retain(tenant.Background())
	if err != nil || !done || deleted != 2 {
		t.Fatalf("deleted %d done %v err %v, want the old run and the one with a resolved wait", deleted, done, err)
	}
	if exists(t, pool, old) || refs(t, pool, old) != 0 || exists(t, pool, waiting) || refs(t, pool, waiting) != 0 {
		t.Fatal("an old run or what points at it is left")
	}
	for name, id := range map[string]string{"object": object, "conversation": conv, "field": field, "young": young, "unshipped": unshipped} {
		if !exists(t, pool, id) {
			t.Fatalf("the %s run is deleted", name)
		}
	}

	// without ClickHouse the outbox does not hold anything
	if deleted, _, err := retainer(t, pool, 90, false, time.Minute).Retain(tenant.Background()); err != nil || deleted != 1 || exists(t, pool, unshipped) {
		t.Fatalf("without ClickHouse: deleted %d err %v", deleted, err)
	}
}

// An open wait keeps its run, even a finished one.
func TestRetentionKeepsOpenWait(t *testing.T) {
	pool := newDB(t)
	id := finishedRuns(t, pool, 1)[0]
	age(t, pool, 100, id)
	exec(t, pool, `INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state) VALUES ($1, $2, 'answer', now(), 'cancel', 'open')`, uuid.New(), id)
	if deleted, _, err := retainer(t, pool, 90, false, time.Minute).Retain(tenant.Background()); err != nil || deleted != 0 {
		t.Fatalf("deleted %d err %v", deleted, err)
	}
}

// Scenario 2.2: without the setting, or with 0, nothing is deleted and no job is scheduled.
func TestRetentionOff(t *testing.T) {
	pool := newDB(t)
	id := finishedRuns(t, pool, 1)[0]
	age(t, pool, 5000, id)
	drv, _, _, _ := stub.Set(&stub.Model{})
	eng, err := run.New(pool, drv, testConfig()) // RetentionDays 0: unset and 0 read the same
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	_ = eng.StopAndCancel(tenant.Background())
	if deleted, _, _ := eng.Retain(tenant.Background()); deleted != 0 || !exists(t, pool, id) {
		t.Fatal("a run is deleted with retention off")
	}
	if n := count(t, pool, `SELECT count(*) FROM river_job WHERE kind = $1`, "charter_retention"); n != 0 {
		t.Fatalf("retention jobs %d", n)
	}
}

// Scenario 2.4: retention runs at start, one job however many cores start; many runs go in batches,
// and a spent budget leaves the rest for the next turn.
func TestRetentionAtStartAndInBatches(t *testing.T) {
	pool := newDB(t)
	id := finishedRuns(t, pool, 1)[0]
	age(t, pool, 100, id)
	// 1200 more old runs, cloned from the first
	exec(t, pool, `INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, status, received_at, finished_at)
		SELECT gen_random_uuid(), agent_version_id, agent, scenario, connection, envelope, state, status, received_at, finished_at
		FROM runs, generate_series(1, 1200) WHERE id = $1`, id)

	deleted, done, err := retainer(t, pool, 90, false, time.Nanosecond).Retain(tenant.Background())
	if err != nil || done || deleted != 500 {
		t.Fatalf("a spent budget: deleted %d done %v err %v, want one batch and more to do", deleted, done, err)
	}

	drv, _, _, _ := stub.Set(&stub.Model{})
	cfg := testConfig()
	cfg.RetentionDays = 90
	for range 2 {
		eng, err := run.New(pool, drv, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Start(tenant.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	}
	waitFor(t, "retention at start", func() bool {
		var n int
		_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM runs WHERE finished_at < now() - interval '90 days'`).Scan(&n)
		return n == 0
	})
	if n := count(t, pool, `SELECT count(*) FROM river_job WHERE kind = $1 AND state NOT IN ('completed', 'cancelled', 'discarded')`, "charter_retention"); n > 1 {
		t.Fatalf("open retention jobs %d", n)
	}
}

// A run being worked on is skipped, not waited for; a delivery whose key is gone starts a new run.
func TestRetentionSkipsLockedAndForgetsDeliveries(t *testing.T) {
	pool := newDB(t)
	ids := finishedRuns(t, pool, 2)
	age(t, pool, 100, ids...)
	ctx := tenant.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM runs WHERE id = $1 FOR UPDATE`, ids[1]); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	deleted, _, err := retainer(t, pool, 90, false, time.Minute).Retain(ctx)
	if err != nil || deleted != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("deleted %d err %v in %v", deleted, err, time.Since(start))
	}
	_ = tx.Rollback(ctx)
	if !exists(t, pool, ids[1]) {
		t.Fatal("the locked run is deleted")
	}

	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	id, dup, err := eng.Accept(ctx, "alert-triage", "triage", envelope("d0", "fp0"))
	if err != nil || dup || id == ids[0] {
		t.Fatalf("a repeated delivery after retention: %s dup %v err %v", id, dup, err)
	}
}

// Runs of many steps: a batch deletes no more than 50 000 steps, but always one run, and the budget
// is checked after each batch. The events of a run go with it.
func TestRetentionBatchBySteps(t *testing.T) {
	pool := newDB(t)
	ids := finishedRuns(t, pool, 6)
	age(t, pool, 100, ids...)
	exec(t, pool, `INSERT INTO run_steps (run_id, state, attempt, kind, parent_seq, status, started_at, finished_at)
		SELECT r.id, 'model', 1, 'tool_call', 1, 'ok', now(), now() FROM runs r, generate_series(1, 10000) WHERE r.id = ANY($1::uuid[])`, ids)
	exec(t, pool, `UPDATE runs SET steps = 10000 WHERE id = ANY($1::uuid[])`, ids)
	exec(t, pool, `INSERT INTO journal_events (kind, run_id, data) SELECT 'step.dropped', id, '{"count": 1}' FROM runs WHERE id = ANY($1::uuid[])`, ids)
	eng := retainer(t, pool, 30, false, time.Nanosecond)
	if n, done, err := eng.Retain(tenant.Background()); err != nil || n != 5 || done {
		t.Fatalf("first Retain (%d, %v, %v), want (5, false)", n, done, err)
	}
	if n, done, err := eng.Retain(tenant.Background()); err != nil || n != 1 || !done {
		t.Fatalf("second Retain (%d, %v, %v), want (1, true)", n, done, err)
	}
	for _, id := range ids {
		if exists(t, pool, id) || refs(t, pool, id) != 0 {
			t.Fatalf("run %s left with %d references", id, refs(t, pool, id))
		}
	}
}

// Bodies older than their retention go from every run, also without a retention of runs; the step rows stay and say the body expired. Instructions go a day after their
// retention, those in use stay.
func TestBodyRetention(t *testing.T) {
	pool := newDB(t)
	ids := finishedRuns(t, pool, 2)
	old, young := ids[0], ids[1]
	age(t, pool, 100, old) // a run old enough to go if runs had a retention: without one it stays
	bodies := func(id string) int {
		return count(t, pool, `SELECT count(*) FROM run_step_bodies WHERE run_id = $1`, id)
	}
	if bodies(old) == 0 || bodies(young) == 0 {
		t.Fatalf("runs without bodies to test: %d %d", bodies(old), bodies(young))
	}
	exec(t, pool, `UPDATE run_step_bodies SET created_at = now() - interval '31 days' WHERE run_id = $1`, old)
	exec(t, pool, `INSERT INTO run_instructions (hash, text, created_at) VALUES
		('stale', 'old rules', now() - interval '32 days'), ('edge', 'rules in use', now() - interval '30 days 12 hours'),
		('fresh', 'new rules', now())`)
	steps := count(t, pool, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND has_body`, old)

	eng := bodyRetainer(t, pool, 0, 30)
	deleted, done, err := eng.Retain(tenant.Background())
	if err != nil || !done || deleted == 0 {
		t.Fatalf("retain: %d %v %v", deleted, done, err)
	}
	if bodies(old) != 0 || bodies(young) == 0 {
		t.Fatalf("bodies left: old %d, young %d", bodies(old), bodies(young))
	}
	if !exists(t, pool, old) || count(t, pool, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND has_body`, old) != steps {
		t.Fatal("the run or its step rows went with the bodies")
	}
	if got := count(t, pool, `SELECT count(*) FROM run_instructions WHERE hash IN ('stale', 'edge', 'fresh') AND $1 = $1`, ""); got != 2 ||
		count(t, pool, `SELECT count(*) FROM run_instructions WHERE hash = $1`, "stale") != 0 {
		t.Fatalf("instructions left: %d", got)
	}
}

// FR-010: journal events go by their own age, also those of a live run of an object, which itself
// is never deleted; events without a run go the same way.
func TestRetentionEventsByAge(t *testing.T) {
	pool := newDB(t)
	id := finishedRuns(t, pool, 1)[0]
	objID := uuid.New()
	exec(t, pool, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT $1, agent, connection, 'k', agent_version_id, 'alice' FROM runs WHERE id = $2`, objID, id)
	exec(t, pool, `UPDATE runs SET object_id = $1, state = 'working', finished_at = NULL WHERE id = $2`, objID, id)
	exec(t, pool, `DELETE FROM journal_events`)
	exec(t, pool, `INSERT INTO journal_events (at, kind, run_id, data) VALUES
		(now() - interval '40 days', 'usage.reconciled', $1, '{"old":true}'),
		(now() - interval '40 days', 'tool.failed', NULL, '{"old":true}'),
		(now() - interval '2 days', 'usage.reconciled', $1, '{}')`, id)

	if _, done, err := retainer(t, pool, 30, true, 0).Retain(tenant.Background()); err != nil || !done {
		t.Fatalf("retain: %v %v", done, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE data ->> 'old' = $1`, "true"); n != 0 {
		t.Fatalf("%d old events stay", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1`, id); n != 1 {
		t.Fatalf("young events of the run: %d", n)
	}
	if !exists(t, pool, id) {
		t.Fatal("the run of the object is deleted")
	}
}

// Story 4.3: a tool event older than the retention goes, with a run or without one (an evaluation);
// with retention off it stays.
func TestRetentionToolEvents(t *testing.T) {
	pool := newDB(t)
	exec(t, pool, `DELETE FROM journal_events`)
	exec(t, pool, `INSERT INTO journal_events (at, kind, run_id, agent, data) VALUES
		(now() - interval '40 days', 'tool.denied', NULL, 'a', '{"old":true}'),
		(now() - interval '2 days', 'tool.denied', NULL, 'a', '{}')`)
	if _, _, err := retainer(t, pool, 0, true, 0).Retain(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE kind = $1`, "tool.denied"); n != 2 {
		t.Fatalf("retention off: %d tool events left", n)
	}
	if _, _, err := retainer(t, pool, 30, true, 0).Retain(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE kind = $1`, "tool.denied"); n != 1 {
		t.Fatalf("retention 30 days: %d tool events left", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE data ->> 'old' = $1`, "true"); n != 0 {
		t.Fatal("the old tool event stays")
	}
}
