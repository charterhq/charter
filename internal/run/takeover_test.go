package run_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// namedCore is an engine with a name in the queue; with stage and point it falls asleep there, once.
func namedCore(t *testing.T, pool *pgxpool.Pool, name string, drv driver.Set, stage, point string) (*run.Engine, *gate) {
	t.Helper()
	cfg := testConfig()
	cfg.ID, cfg.RetryPolicy = name, nowRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := newGate()
	var slept atomic.Bool
	run.SetPause(eng, func(s, p string) {
		if s == stage && p == point && slept.CompareAndSwap(false, true) {
			_ = g.wait(context.Background()) // asleep whole: no context reaches it
		}
	})
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng, g
}

// asleep stops an engine from taking new work without touching what it does.
func asleep(t *testing.T, eng *run.Engine) <-chan error { t.Helper(); return drain(eng, false) }

// takeOver wants at least so many jobs: the queue of the lost core may not have written the ends of earlier steps.
func takeOver(t *testing.T, eng *run.Engine, pool *pgxpool.Pool, least int) {
	t.Helper()
	n, err := eng.TakeOver(context.Background(), pool, "two", []string{"one"})
	if err != nil || n < least {
		t.Fatalf("took %d jobs over, want %d: %v", n, least, err)
	}
}

// A core falls asleep at the start and at the end of every stage, another takes its step over and ends the run, and
// the first one wakes up: the action is called once, the answer is posted once, the run goes through each stage once.
func TestTakeoverAtEveryStage(t *testing.T) {
	scn := act
	scn.Approval = nil
	places := make(chan struct{}, 2) // each has two cores and their connections
	for _, stage := range []run.State{run.Accepted, run.Filtering, run.Preparing, run.Modeling, run.Validating, run.Checking, run.Executing, run.Responding, run.Recording} {
		for _, point := range []string{"begun", "done"} {
			t.Run(string(stage)+" "+point, func(t *testing.T) {
				t.Parallel()
				places <- struct{}{}
				t.Cleanup(func() { <-places })
				pool := newDB(t)
				applyAgent(t, pool, scn)
				ctx := tenant.Background()
				answer := []string{`{"summary":"Disk full on db01"}`}
				drv1, tools1, ch1, _ := stub.Set(&stub.Model{Outputs: answer})
				one, g := namedCore(t, pool, "one", drv1, string(stage), point)
				id, _, err := one.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
				if err != nil {
					t.Fatal(err)
				}
				g.came(t)
				ended := asleep(t, one)

				drv2, tools2, ch2, _ := stub.Set(&stub.Model{Outputs: answer})
				two, _ := namedCore(t, pool, "two", drv2, "", "")
				takeOver(t, two, pool, 1)
				status := waitDone(t, pool, id)
				before := path(stages(t, pool, id))
				close(g.out)
				drained(t, ended)

				want, answers := run.StatusOK, 1
				if stage == run.Executing && point == "done" {
					want, answers = run.StatusFailed, 0 // the call was marked and its outcome was not written: people look
				}
				if status != want {
					t.Fatalf("status %q, want %q: %s", status, want, runError(t, pool, id))
				}
				if n := tools1.CallCount() + tools2.CallCount(); n != 1 {
					t.Errorf("the action was called %d times", n)
				}
				if n := ch1.PostCount() + ch2.PostCount(); n != answers {
					t.Errorf("%d messages were posted, want %d", n, answers)
				}
				if after := path(stages(t, pool, id)); after != before {
					t.Errorf("the core that woke up wrote to the run:\n%s\n%s", before, after)
				}
				if n := count(t, pool, `SELECT count(*) FROM journal_events WHERE run_id = $1 AND kind = 'run.handed_over'
					AND data ->> 'reason' = 'lost' AND data ->> 'from' = 'one' AND data ->> 'to' = 'two'`, id); n != 1 {
					t.Errorf("%d events of the takeover", n)
				}
				waitFor(t, "no job is left", func() bool {
					return count(t, pool, `SELECT count(*) FROM river_job WHERE args ->> 'run_id' = $1 AND state NOT IN ('completed', 'discarded')`, id) == 0
				})
			})
		}
	}
}

// A core falls asleep before it asks people, another asks and gets the answer, the first one wakes up: there is one
// wait, one question, and the action goes with the word that was given.
func TestTakeoverOfAnApproval(t *testing.T) {
	for _, point := range []string{"begun", "done"} {
		t.Run(point, func(t *testing.T) {
			pool := newDB(t)
			applyAgent(t, pool, act)
			ctx, answer := tenant.Background(), []string{`{"summary":"Disk full on db01"}`}
			drv1, tools1, ch1, _ := stub.Set(&stub.Model{Outputs: answer})
			one, g := namedCore(t, pool, "one", drv1, string(run.Approving), point)
			id, _, _ := one.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
			g.came(t)
			ended := asleep(t, one)
			drv2, tools2, ch2, _ := stub.Set(&stub.Model{Outputs: answer})
			two, _ := namedCore(t, pool, "two", drv2, "", "")
			takeOver(t, two, pool, 1)
			asked := ch2
			if point == "done" {
				asked = ch1 // it had asked before it fell asleep
			}
			wait, fp := approvalOf(t, asked)
			if err := two.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, id); status != run.StatusOK {
				t.Fatalf("status %q: %s", status, runError(t, pool, id))
			}
			close(g.out)
			drained(t, ended)
			if n := len(ch1.ApprovalRequests()) + len(ch2.ApprovalRequests()); n != 1 {
				t.Errorf("people were asked %d times", n)
			}
			if n := tools1.CallCount() + tools2.CallCount(); n != 1 {
				t.Errorf("the action was called %d times", n)
			}
			if n := count(t, pool, `SELECT count(*) + 10 * count(*) FILTER (WHERE state = 'open') FROM waits WHERE run_id = $1`, id); n != 1 {
				t.Errorf("%d waits, ten for each open one", n)
			}
		})
	}
}

// The calls of a lost attempt are paid for and do not count in the limits of the run; the job keeps its attempts.
func TestTakeoverOfAModelCall(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{sc004Events()}}
	drv, _, _, _ := stub.Set(model)
	drv.Model = gatedModel{Model: model, g: g}
	one, _ := namedCore(t, pool, "one", drv, "", "")
	id, _, _ := one.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	ended := asleep(t, one)
	waitFor(t, "the calls are recorded", func() bool {
		return count(t, pool, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'model_call' AND status = 'ok'`, id) >= 2
	})

	next := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	drv2, _, _, _ := stub.Set(next)
	two, _ := namedCore(t, pool, "two", drv2, "", "")
	takeOver(t, two, pool, 1)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q: %s", status, runError(t, pool, id))
	}
	if next.SpentSteps[0] != 0 || next.Spent[0] != 0 {
		t.Errorf("the lost attempt took %d model and %d tool calls from the run", next.SpentSteps[0], next.Spent[0])
	}
	paid := `SELECT model_calls * 1000000 + tokens_in + tokens_out FROM runs WHERE id = $1`
	before := count(t, pool, paid, id)
	if before < 3_000_000 {
		t.Errorf("the calls of the lost attempt are not counted: %d", before)
	}
	// awake again, the core learns that the step is gone: its model is cut and nothing is paid twice
	one.CutTaken(context.Background(), pool)
	drained(t, ended)
	if !g.cut.Load() {
		t.Error("the step of the core that woke up was not cut")
	}
	if after := count(t, pool, paid, id); after != before {
		t.Errorf("the run was charged again: %d, then %d", before, after)
	}
}

// The queue may not have heard that a step was done when its core was lost: the run has its next job, is over, or
// waits for people who were asked. Nothing is done again, and nobody is asked twice.
func TestTakeoverOfAFinishedStep(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	ctx := tenant.Background()
	drv, tools, ch, _ := stub.Set(&stub.Model{Outputs: []string{`{"summary":"Disk full on db01"}`}})
	eng, _ := namedCore(t, pool, "two", drv, "", "")
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	wait, fp := approvalOf(t, ch)
	lose := func(which string) {
		t.Helper()
		waitFor(t, "the jobs are finished", func() bool {
			return count(t, pool, `SELECT count(*) FROM river_job WHERE args ->> 'run_id' = $1 AND state = 'running'`, id) == 0
		})
		exec(t, pool, `UPDATE river_job SET state = 'running', finalized_at = NULL, attempted_by = '{one}' WHERE id = (
			SELECT id FROM river_job WHERE kind = 'charter_run_step' AND args ->> 'run_id' = $1 ORDER BY id `+which+` LIMIT 1)`, id)
	}
	jobs := func() int {
		return count(t, pool, `SELECT count(*) FROM river_job WHERE kind = 'charter_run_step' AND args ->> 'run_id' = $1`, id)
	}
	n := jobs()
	waitFor(t, "the question is remembered", func() bool {
		return count(t, pool, `SELECT count(*) FROM waits WHERE run_id = $1 AND asked_at IS NOT NULL`, id) == 1
	})
	lose("ASC") // the run went on already
	takeOver(t, eng, pool, 1)
	lose("DESC") // the run waits for people
	takeOver(t, eng, pool, 1)
	if jobs() != n {
		t.Fatalf("%d jobs, there were %d", jobs(), n)
	}
	// lost between the wait and the message: people are asked
	exec(t, pool, `UPDATE waits SET asked_at = NULL WHERE run_id = $1`, id)
	lose("DESC")
	takeOver(t, eng, pool, 1)
	waitFor(t, "people are asked", func() bool { return len(ch.ApprovalRequests()) == 2 })
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK || tools.CallCount() != 1 {
		t.Fatalf("status %q, %d calls: %s", status, tools.CallCount(), runError(t, pool, id))
	}
	n = jobs()
	lose("DESC") // the run is over
	takeOver(t, eng, pool, 1)
	if jobs() != n {
		t.Fatalf("a finished run got a job")
	}
}

// A step that takes the core with it every time ends its run, also when the run was being recorded.
func TestTakeoverEndsARunThatLosesCores(t *testing.T) {
	for _, stage := range []run.State{run.Modeling, run.Approving, run.Recording} {
		t.Run(string(stage), func(t *testing.T) {
			pool := newDB(t)
			scn := advise
			if stage == run.Approving {
				scn = act
			}
			applyAgent(t, pool, scn)
			drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise","summary":"x"}`}})
			one, g := namedCore(t, pool, "one", drv, string(stage), "begun")
			id, _, _ := one.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
			g.came(t)
			ended := asleep(t, one)
			if stage == run.Approving { // it had opened the wait and was lost before the question
				exec(t, pool, `WITH d AS (INSERT INTO drafts (id, run_id, action, fingerprint, initiator) VALUES (gen_random_uuid(), $1, '{}', 'f', '') RETURNING id)
					INSERT INTO waits (id, run_id, kind, draft_id, deadline, on_timeout, state) SELECT gen_random_uuid(), $1, 'approval', d.id, now() + interval '1 hour', 'cancel', 'open' FROM d`, id)
			}
			exec(t, pool, `UPDATE river_job SET attempt = max_attempts WHERE args ->> 'run_id' = $1 AND state = 'running'`, id)
			drv2, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
			two, _ := namedCore(t, pool, "two", drv2, "", "")
			takeOver(t, two, pool, 1)
			if status, why := waitDone(t, pool, id), runError(t, pool, id); status != run.StatusFailed || why != string(stage)+": the core that did the step was lost, 5 attempts" {
				t.Fatalf("status %q: %s", status, why)
			}
			if n := count(t, pool, `SELECT count(*) FROM runs WHERE id = $1 AND finished_at IS NOT NULL`, id); n != 1 {
				t.Error("the run has no end")
			}
			if n := count(t, pool, `SELECT count(*) FROM waits WHERE run_id = $1 AND state = 'open'`, id); n != 0 {
				t.Error("people are still asked about a run that failed")
			}
			close(g.out)
			drained(t, ended)
		})
	}
}

// Deadlines and events of a lost core go on with the attempts they have; work that comes again by itself is finished.
func TestTakeoverOfOtherJobs(t *testing.T) {
	pool := newDB(t)
	drv, _, _, _ := stub.Set(&stub.Model{})
	eng, err := run.New(pool, drv, testConfig()) // not started: the jobs stay as they are put
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"charter_wait_deadline", "charter_webhook_event", "charter_journal_ship", "charter_canary"} {
		exec(t, pool, `INSERT INTO river_job (kind, args, state, attempt, max_attempts, attempted_at, attempted_by)
			VALUES ($1, '{"org":"00000000-0000-0000-0000-000000000001"}', 'running', 2, 25, now(), '{zero,one}')`, kind)
	}
	takeOver(t, eng, pool, 4)
	var again, ended int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FILTER (WHERE state = 'available' AND attempt = 2 AND max_attempts = 25
			AND kind IN ('charter_wait_deadline', 'charter_webhook_event')), count(*) FILTER (WHERE state = 'discarded') FROM river_job`).Scan(&again, &ended); err != nil {
		t.Fatal(err)
	}
	if again != 2 || ended != 4 {
		t.Fatalf("%d jobs go on, %d ended", again, ended)
	}
	if n, err := eng.TakeOver(context.Background(), pool, "two", []string{"one"}); n != 0 || err != nil {
		t.Fatalf("%d jobs again: %v", n, err)
	}
}

// A job the queue counts as of this core and nobody does goes back after two looks; one that is being done stays.
func TestOrphans(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx, g := tenant.Background(), newGate()
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}
	drv, _, _, _ := stub.Set(model)
	drv.Model = gatedModel{Model: model, g: g}
	eng, _ := namedCore(t, pool, "one", drv, "", "")
	busy, _, _ := eng.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	g.came(t)
	exec(t, pool, `INSERT INTO river_job (kind, args, state, attempt, max_attempts, attempted_at, attempted_by) VALUES ('charter_wait_deadline', '{}', 'running', 1, 25, now(), '{one}')`)
	waitFor(t, "the queue knows of the steps that ended", func() bool {
		return count(t, pool, `SELECT count(*) FROM river_job WHERE state = 'running' AND $1 <> ''`, busy) == 2
	})
	for look, want := range []int{0, 1, 0} {
		if n, err := eng.TakeOrphans(context.Background(), pool, "one"); err != nil || n != want {
			t.Fatalf("look %d: %d jobs, want %d: %v", look+1, n, want, err)
		}
	}
	close(g.out)
	if status := waitDone(t, pool, busy); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if model.CallCount() != 1 {
		t.Fatalf("a step that was being done was taken: %d calls", model.CallCount())
	}
}
