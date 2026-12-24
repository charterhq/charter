package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// Of three cores one is killed and one falls asleep in the middle of their steps, with a limit of a step of an hour.
// The third takes everything over within two minutes, every change is made once, and the one that wakes up changes
// nothing any more.
func TestLostCoresAreTakenOver(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes and waits for them to be missed")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool := testdb.New(t)
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=400ms"})
	applyTracker(t, pool, tracker.URL)
	model, _ := slowModel(t, 4*time.Second)
	bin := buildCore(t)
	// few connections: the server of the tests has a hundred for every package at once
	url := pool.Config().ConnString()
	if strings.Contains(url, "?") {
		url += "&pool_max_conns=4"
	} else {
		url += "?pool_max_conns=4"
	}
	env := append(coreEnv(pool, model), "CHARTER_DATABASE_URL="+url, "CHARTER_STEP_TIMEOUT=1h", "CHARTER_WORKERS=5")
	var cores []*coreProcess
	for range 3 {
		cores = append(cores, startCore(t, bin, env...))
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := pool.QueryRow(tenant.Background(), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	time.Sleep(62 * time.Second) // the one that stays has been there for long enough to judge

	const events = 40
	var p proxy
	p.add(cores[0])
	var wg sync.WaitGroup
	for i := range events {
		wg.Go(func() {
			if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d}`, i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	time.Sleep(2 * time.Second)
	gone := time.Now()
	_ = cores[1].cmd.Process.Kill()
	_ = cores[2].cmd.Process.Signal(syscall.SIGSTOP)
	held := count(`SELECT count(*) FROM river_job WHERE state = 'running' AND kind = 'charter_run_step'`)
	for count(`SELECT count(*) FROM runs WHERE state <> 'done'`) > 0 && time.Since(gone) < 2*time.Minute {
		time.Sleep(200 * time.Millisecond)
	}
	took := time.Since(gone)
	history := `SELECT count(*)::int * 1000 + (SELECT count(*)::int FROM run_steps) FROM runs WHERE status = 'ok'`
	before := count(history)
	_ = cores[2].cmd.Process.Signal(syscall.SIGCONT)
	time.Sleep(6 * time.Second)

	// a change that was on its way when its core went is not made again: people look at such a run
	unknown := count(`SELECT count(*) FROM runs WHERE status = 'failed' AND error LIKE '%outcome unknown%'`)
	ok, lost := count(`SELECT count(*) FROM runs WHERE status = 'ok'`), count(`SELECT count(*) FROM journal_events WHERE kind = 'run.handed_over' AND data ->> 'reason' = 'lost'`)
	t.Logf("%d steps were held, %d taken over, %d of %d runs ok and %d unknown in %s, %d changes", held, lost, ok, events, unknown, took.Round(time.Second), tracker.Count("create_issue"))
	if ok+unknown != events || lost == 0 {
		var why string
		_ = pool.QueryRow(tenant.Background(), `SELECT coalesce(string_agg(DISTINCT state || ' ' || status || ' ' || error, '; '), '') FROM runs WHERE status <> 'ok'`).Scan(&why)
		t.Errorf("want every run at its end: %s\n%s", why, cores[0].text())
	}
	if n := tracker.Count("create_issue"); n < ok || n > ok+unknown {
		t.Errorf("%d changes for %d runs", n, ok)
	}
	if n := count(`SELECT count(*) FROM (SELECT run_id FROM run_steps WHERE kind = 'action' AND status = 'ok' GROUP BY run_id HAVING count(*) > 1) x`); n > 0 {
		t.Errorf("%d runs made their change twice", n)
	}
	if after := count(history); after != before {
		t.Errorf("the core that woke up wrote to the journal: %d, then %d", before, after)
	}
	if strings.Contains(cores[0].text(), "panic") || cores[2].answers("/readyz") != 200 {
		t.Error("a core is not well after it")
		_, _ = fmt.Fprintln(os.Stderr, cores[2].text())
	}
}
