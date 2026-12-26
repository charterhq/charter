package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// The core of an earlier release (CHARTER_NEIGHBOR_AGENTD, a binary) and this one work side by side on one database,
// as they do while one replaces the other: both take events and end them, a person stays logged in, a stop at one
// holds at the other, and what one gives back in the middle of a step the other ends without a repeated
// change. .github/neighbor.sh builds the binary.
func TestNeighbor(t *testing.T) {
	earlier := os.Getenv("CHARTER_NEIGHBOR_AGENTD")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	pool := testdb.New(t)
	tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=400ms"})
	applyTracker(t, pool, tracker.URL)
	model, _ := slowModel(t, 3*time.Second)
	env := append(coreEnv(pool, model), "CHARTER_DRAIN_TIMEOUT=1s", "CHARTER_PUBLIC_URL=http://charter.example.com")
	ctx := tenant.Background()
	count := func(q string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	idle := func(what string) {
		t.Helper()
		for deadline := time.Now().Add(90 * time.Second); count(`SELECT count(*) FROM runs WHERE state <> 'done'`) > 0; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d runs do not end", what, count(`SELECT count(*) FROM runs WHERE state <> 'done'`))
			}
		}
	}
	sent := 0
	send := func(c *coreProcess) {
		t.Helper()
		sent++
		p := proxy{up: c}
		if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d}`, sent)); err != nil {
			t.Fatal(err)
		}
	}
	good := func(what string) {
		t.Helper()
		idle(what)
		if ok, changes := count(`SELECT count(*) FROM runs WHERE status = 'ok'`), tracker.Count("create_issue"); ok != sent || changes != sent {
			var why string
			_ = pool.QueryRow(ctx, `SELECT coalesce(string_agg(DISTINCT status || ' ' || error, '; '), '') FROM runs WHERE status <> 'ok'`).Scan(&why)
			t.Fatalf("%s: %d events, %d runs ok, %d changes: %s", what, sent, ok, changes, why)
		}
	}

	// this one has migrated: the earlier core starts on the schema it does not know
	bin := buildCore(t)
	now := startCore(t, bin, env...)
	startOld := func() *coreProcess { return startEarlier(t, earlier, env...) }
	old := startOld()
	for i := range 20 {
		send([]*coreProcess{now, old}[i%2])
	}
	good("side by side")

	// who logged in at one core is logged in at the other, both ways
	for _, way := range [][2]*coreProcess{{now, old}, {old, now}} {
		req, _ := http.NewRequest(http.MethodPost, way[0].url+"/v1/auth/token", nil)
		req.Header.Set("Authorization", "Bearer a-token-of-the-test")
		req.Header.Set("Origin", "http://charter.example.com")
		req.Header.Set("X-Charter-Request", "1")
		login, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = login.Body.Close()
		if login.StatusCode != http.StatusOK || len(login.Cookies()) == 0 {
			t.Fatalf("login: %s", login.Status)
		}
		req, _ = http.NewRequest(http.MethodGet, way[1].url+"/v1/me", nil)
		req.AddCookie(login.Cookies()[0])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("a session of the other core: %s", resp.Status)
		}
	}

	// a stop at one core holds at the other, both ways
	for _, way := range [][2]*coreProcess{{now, old}, {old, now}} {
		act := func(what string) {
			t.Helper()
			req, _ := http.NewRequest(http.MethodPost, way[0].url+"/v1/agents/alert-triage/"+what, strings.NewReader(`{"reason":"a test"}`))
			req.Header.Set("Authorization", "Bearer a-token-of-the-test")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				t.Fatalf("%s: %s", what, resp.Status)
			}
		}
		act("stop")
		before := tracker.Count("create_issue")
		p := proxy{up: way[1]}
		if err := p.post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", `{"held":"`+way[1].url+`"}`); err != nil {
			t.Fatal(err)
		}
		idle("stopped")
		if n := tracker.Count("create_issue"); n != before {
			t.Fatal("an event was worked on while the agent is stopped at the other core")
		}
		act("resume")
	}
	if n := count(`SELECT count(*) FROM runs WHERE status = 'suspended'`); n != 2 {
		t.Fatalf("%d runs suspended, want 2", n)
	}

	// one core leaves in the middle of its steps, the other ends them
	leaves := func(c *coreProcess, again func() *coreProcess) *coreProcess {
		t.Helper()
		handed := `SELECT count(*) FROM journal_events WHERE kind = 'run.handed_over'`
		for round := 1; ; round++ {
			before := count(handed)
			for range 6 {
				send(c)
			}
			time.Sleep(700 * time.Millisecond)
			_ = c.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-c.done:
				if err != nil {
					t.Fatalf("a core ended with %v:\n%s", err, c.text())
				}
			case <-time.After(70 * time.Second):
				t.Fatalf("a core does not end:\n%s", c.text())
			}
			good("given to the other core")
			if count(handed) > before {
				return again()
			}
			if round == 5 {
				t.Fatal("no step was handed over: the test did not see what it is for")
			}
			c = again()
		}
	}
	if old.ready() { // 0.33.0 knows no /readyz and cuts its steps when it stops
		old = leaves(old, startOld)
	}
	leaves(now, func() *coreProcess { return startCore(t, bin, env...) })
	send(old)
	good("the earlier core after it")
}

// startEarlier starts the core of an earlier release and waits until it takes requests: /healthz answers before that,
// and a release without /readyz has no 503 there.
func startEarlier(t *testing.T, bin string, env ...string) *coreProcess {
	t.Helper()
	c := startCoreAt(t, "/healthz", bin, env...)
	for deadline := time.Now().Add(30 * time.Second); c.answers("/readyz") == http.StatusServiceUnavailable; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the earlier core does not get ready:\n%s", c.text())
		}
	}
	return c
}
