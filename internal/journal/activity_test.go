package journal_test

import (
	"testing"
	"time"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// The activity of agents: what runs, what is stuck and waits, the day, the last run that counts; an
// owner sees only his agents.
func TestActivity(t *testing.T) {
	s := newStand(t, journal.Options{RescueAfter: time.Minute})
	ctx := tenant.Background()
	alice := testdb.Account(t, s.pool, "https://idp.example", "sub-alice", "alice")
	if _, err := s.pool.Exec(ctx, `UPDATE agents SET owner_id = $1 WHERE name = 'alpha'`, alice); err != nil {
		t.Fatal(err)
	}
	// alpha: two running in s1 (one stuck), one failed in s2 an hour ago and a cancelled one after it,
	// an ok one two days ago
	s.add(run{Agent: "alpha", Scenario: "s1", State: "model", Ago: time.Minute, StateChangedAgo: time.Second})
	s.add(run{Agent: "alpha", Scenario: "s1", State: "model", Ago: 2 * time.Hour, StateChangedAgo: time.Hour})
	failed := s.add(run{Agent: "alpha", Scenario: "s2", Status: "failed", Ago: time.Hour})
	s.add(run{Agent: "alpha", Scenario: "s2", Status: "cancelled", Ago: 30 * time.Minute})
	s.add(run{Agent: "alpha", Scenario: "s2", Ago: 48 * time.Hour})
	// beta: one waits for an approval
	waiting := s.add(run{Agent: "beta", Scenario: "s", State: "approving", Ago: time.Minute, StateChangedAgo: time.Second})
	if _, err := s.pool.Exec(ctx, `INSERT INTO waits (id, run_id, kind, deadline, on_timeout, state)
		VALUES (gen_random_uuid(), $1, 'approval', now() + interval '1 day', 'cancel', 'open')`, waiting); err != nil {
		t.Fatal(err)
	}

	all, err := s.j.For(everything).Activity(ctx, []string{"alpha", "beta", "gamma"})
	if err != nil {
		t.Fatal(err)
	}
	a := all["alpha"]
	if a.Open != (journal.Open{Running: 2, Stuck: 1}) || a.Day != (journal.Day{Runs: 4, Failed: 1}) {
		t.Errorf("alpha: open %+v, day %+v", a.Open, a.Day)
	}
	if a.LastFinished == nil || a.LastFinished.RunID != failed || a.LastFinished.Status != "failed" {
		t.Errorf("alpha: the last finished that counts is the failed one, not the cancelled one after it: %+v", a.LastFinished)
	}
	if a.LastRunAt == nil || time.Since(*a.LastRunAt) > 2*time.Minute {
		t.Errorf("alpha: last run %v", a.LastRunAt)
	}
	if s1 := a.Scenarios["s1"]; s1 == nil || s1.Running != 2 || s1.Stuck != 1 || s1.DayRuns != 2 {
		t.Errorf("alpha s1: %+v", s1)
	}
	if s2 := a.Scenarios["s2"]; s2 == nil || s2.DayRuns != 2 || s2.DayFailed != 1 || s2.Running != 0 {
		t.Errorf("alpha s2: %+v", s2)
	}
	if b := all["beta"]; b.Open != (journal.Open{Running: 1, Waiting: 1}) || b.LastFinished != nil {
		t.Errorf("beta: open %+v, finished %+v", b.Open, b.LastFinished)
	}
	if g := all["gamma"]; g.LastRunAt != nil || len(g.Scenarios) != 0 {
		t.Errorf("gamma without runs: %+v", g)
	}

	// alice sees alpha; beta is not hers: not a row, not a number
	mine, err := s.j.For(access.ForAccount(alice)).Activity(ctx, []string{"alpha", "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if mine["alpha"].Open.Running != 2 {
		t.Errorf("alice's alpha: %+v", mine["alpha"].Open)
	}
	if b := mine["beta"]; b.Open != (journal.Open{}) || b.Day != (journal.Day{}) || b.LastRunAt != nil || len(b.Scenarios) != 0 {
		t.Errorf("alice sees beta: %+v", b)
	}
}
