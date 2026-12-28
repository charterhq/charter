package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/metrics"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// five is a run of five changes: a note and an assignee go by themselves, the label, the status and the message wait for
// one answer.
func five(edit func(steps []run.ActionStep)) run.Scenario {
	steps := []run.ActionStep{
		{ID: "note", Title: "Write a note", Function: "tracker.comment", Input: "note"},
		{ID: "assign", Title: "Assign", Function: "tracker.assign", Input: "assign"},
		{ID: "label", Title: "Set the label", Function: "tracker.label", Input: "label", Ask: true},
		{ID: "status", Title: "Change the status", Function: "tracker.move", Input: "status", Ask: true},
		{ID: "tell", Title: "Write to the channel", Function: "chat.send", Input: "tell"},
	}
	if edit != nil {
		edit(steps)
	}
	scn := run.Scenario{Name: "triage", Level: 2, ModelClass: "balanced", Autonomy: "act", OutputSchema: json.RawMessage(`{"type":"object"}`)}
	scn.SetActions(steps, &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel"})
	return scn
}

const allFive = `{"note":{"n":1},"assign":{"n":2},"label":{"n":3},"status":{"n":4},"tell":{"n":5}}`

type listRun struct {
	pool  *pgxpool.Pool
	eng   *run.Engine
	tools *stub.Tools
	ch    *stub.Channel
	id    string
}

func startList(t *testing.T, scn run.Scenario, output string, before func(l *listRun), edit ...func(c *run.Config)) *listRun {
	t.Helper()
	l := &listRun{pool: newDB(t)}
	applyAgent(t, l.pool, scn)
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	for _, f := range edit {
		f(&cfg)
	}
	var drv driver.Set
	drv, l.tools, l.ch, _ = stub.Set(&stub.Model{Outputs: []string{output, output}})
	var err error
	if l.eng, err = run.New(l.pool, drv, cfg); err != nil {
		t.Fatal(err)
	}
	if err := l.eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = l.eng.StopAndCancel(ctx)
	})
	if before != nil {
		before(l)
	}
	if l.id, _, err = l.eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1")); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *listRun) asked(t *testing.T) driver.ApprovalRequest {
	t.Helper()
	var r driver.ApprovalRequest
	waitFor(t, "the question", func() (ok bool) { r, ok = l.ch.LastApproval(); return ok })
	return r
}

// calls are the functions called, in their order.
func (l *listRun) calls() string {
	var out []string
	for _, c := range l.tools.CallList() {
		out = append(out, strings.TrimPrefix(c, "alert-triage/"))
	}
	return strings.Join(out, " ")
}

func (l *listRun) steps(t *testing.T) string {
	t.Helper()
	rows, err := l.pool.Query(tenant.Background(), `SELECT step || '=' || state || CASE WHEN reason <> '' THEN '/' || reason ELSE '' END FROM drafts WHERE run_id = $1 ORDER BY idx`, l.id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " ")
}

// ends checks how the run ended: its status and count, the steps, the calls made and what people read last.
func (l *listRun) ends(t *testing.T, status, count, steps, calls string, says ...string) {
	t.Helper()
	if got := waitDone(t, l.pool, l.id); got != status {
		t.Errorf("status %q, want %q: %s", got, status, runError(t, l.pool, l.id))
	}
	var got string
	_ = l.pool.QueryRow(tenant.Background(), `SELECT changes_done || '/' || changes_total FROM runs WHERE id = $1`, l.id).Scan(&got)
	if got != count {
		t.Errorf("count %s, want %s", got, count)
	}
	if got := l.steps(t); got != steps {
		t.Errorf("steps %s\nwant  %s", got, steps)
	}
	if got := l.calls(); got != calls {
		t.Errorf("calls %q, want %q", got, calls)
	}
	last, _ := l.ch.LastPost()
	for _, s := range says {
		if !strings.Contains(last.Text+string(last.Data), s) {
			t.Errorf("people do not read %q in: %s", s, last.Text)
		}
	}
	if n := l.ch.PostCount(); n != 1 {
		t.Errorf("%d messages, want one", n)
	}
}

func TestListAsksOnceForTheRest(t *testing.T) {
	l := startList(t, five(nil), allFive, nil)
	q := l.asked(t)
	if got := l.calls(); got != "tracker.comment tracker.assign" {
		t.Fatalf("before the answer: %s", got)
	}
	if len(q.Steps) != 5 || q.Steps[0].State != driver.StepDone || q.Steps[4].State != driver.StepWaiting || q.Steps[4].Title != "Write to the channel" {
		t.Errorf("the channel gets %+v", q.Steps)
	}
	if s := string(q.Action); !strings.Contains(s, "Set the label") || !strings.Contains(s, "chat.send") || strings.Contains(s, "Assign") {
		t.Errorf("the question shows %s", s)
	}
	ctx := tenant.Background()
	if err := l.eng.Resolve(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, "other", true); !errors.Is(err, run.ErrFingerprint) {
		t.Fatalf("another fingerprint: %v", err)
	}
	if err := l.eng.Resolve(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	l.ends(t, run.StatusOK, "5/5", "note=done assign=done label=done status=done tell=done",
		"tracker.comment tracker.assign tracker.label tracker.move chat.send", "done 5 of 5")
	if err := l.eng.Resolve(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, true); !errors.Is(err, run.ErrWaitClosed) {
		t.Errorf("a second answer: %v", err)
	}
	if n := len(l.ch.ApprovalRequests()); n != 1 {
		t.Errorf("%d questions", n)
	}
}

func TestListUnticked(t *testing.T) {
	l := startList(t, five(func(s []run.ActionStep) { s[4].Needs = []string{"status"} }), allFive, nil)
	q, ctx := l.asked(t), tenant.Background()
	seen, err := l.eng.PreviewAnswer(ctx, q.WaitID, []string{"label", "tell"})
	if err != nil || len(seen) != 5 || seen[3].State != run.StepDeclined || seen[4].State != run.StepDeclined || seen[4].Detail != "status" || seen[2].State != run.StepWaiting {
		t.Fatalf("preview: %v %+v", err, seen)
	}
	yes := func(steps ...string) error {
		return l.eng.ResolveAsPerson(ctx, q.WaitID, run.Approver{Name: "alice", Account: people["alice"], Steps: steps}, q.Fingerprint, true, true)
	}
	if err := yes("label", "tell"); !errors.Is(err, run.ErrStepsChanged) {
		t.Fatalf("a step without the one it needs: %v", err)
	}
	if err := yes("label"); err != nil {
		t.Fatal(err)
	}
	l.ends(t, run.StatusOK, "3/3", "note=done assign=done label=done status=declined/person tell=declined/needs",
		"tracker.comment tracker.assign tracker.label", "done 3 of 3", "left out by a person")
}

func TestListNo(t *testing.T) {
	for name, steps := range map[string][]string{"no": nil, "nothing ticked": {}} {
		t.Run(name, func(t *testing.T) {
			l := startList(t, five(nil), allFive, nil)
			q := l.asked(t)
			if err := l.eng.ResolveAsPerson(tenant.Background(), q.WaitID, run.Approver{Name: "alice", Account: people["alice"], Steps: steps}, q.Fingerprint, steps != nil, true); err != nil {
				t.Fatal(err)
			}
			l.ends(t, run.StatusCancelled, "2/5", "note=done assign=done label=rejected status=rejected tell=rejected", "tracker.comment tracker.assign", "done 2 of 5", "not agreed to")
		})
	}
}

func TestListFailures(t *testing.T) {
	no, lost, away := &driver.ToolError{Text: "no such label"}, errors.New("connection reset after the request was sent"), fmt.Errorf("%w: gateway down", driver.ErrNotSent)
	alone := func(edit func(s []run.ActionStep)) run.Scenario {
		return five(func(s []run.ActionStep) {
			s[2].Ask, s[3].Ask = false, false
			if edit != nil {
				edit(s)
			}
		})
	}
	all := "tracker.comment tracker.assign tracker.label tracker.move chat.send"
	for _, c := range []struct {
		name                        string
		edit                        func(s []run.ActionStep)
		fail                        []error
		status, count, steps, calls string
		says                        []string
	}{
		{"the system says no", nil, []error{no}, run.StatusPartial, "4/5", "note=done assign=done label=refused status=done tell=done", all, []string{"done 4 of 5", "Set the label", "no such label"}},
		{"the answer is lost", nil, []error{lost}, run.StatusPartial, "4/5", "note=done assign=done label=unknown status=done tell=done", all, []string{"check by hand"}},
		{"an important one", func(s []run.ActionStep) { s[2].Important = true }, []error{no}, run.StatusPartial, "2/5",
			"note=done assign=done label=refused status=not_run/important tell=not_run/important", "tracker.comment tracker.assign tracker.label", []string{"it is important"}},
		{"one another needs", func(s []run.ActionStep) { s[4].Needs = []string{"label"} }, []error{lost}, run.StatusPartial, "3/5",
			"note=done assign=done label=unknown status=done tell=skipped/needs", "tracker.comment tracker.assign tracker.label tracker.move", []string{`for "Set the label" is not`}},
		{"it did not leave at first", nil, []error{away}, run.StatusOK, "5/5", "note=done assign=done label=done status=done tell=done",
			"tracker.comment tracker.assign tracker.label tracker.label tracker.move chat.send", nil},
		{"it never leaves", nil, []error{away, away, away, away, away}, run.StatusPartial, "4/5", "note=done assign=done label=refused status=done tell=done",
			"tracker.comment tracker.assign tracker.label tracker.label tracker.label tracker.move chat.send", []string{"gateway down"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			l := startList(t, alone(c.edit), allFive, func(l *listRun) { l.tools.Failures = map[string][]error{"tracker.label": slices.Clone(c.fail)} })
			l.ends(t, c.status, c.count, c.steps, c.calls, c.says...)
		})
	}
}

// Nothing is done and something failed: people hear of it once, as of any failure.
func TestListNothingDone(t *testing.T) {
	scn := five(nil)
	scn.SetActions(scn.Actions[:1], nil)
	l := startList(t, scn, allFive, func(l *listRun) {
		l.tools.Deny = map[string]error{"tracker.comment": fmt.Errorf("%w: no access", driver.ErrDenied)}
	})
	l.ends(t, run.StatusFailed, "0/1", "note=refused", "", "no access")
}

// The agent decided that there is nothing to change: people get its answer.
func TestListNothingToDo(t *testing.T) {
	l := startList(t, five(nil), `{"note":null,"why":"all is well"}`, nil)
	l.ends(t, run.StatusOK, "0/0", "note=skipped/condition assign=skipped/condition label=skipped/condition status=skipped/condition tell=skipped/condition", "", "all is well")
}

func TestListInShadow(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, five(nil))
	eng, tools, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{allFive}})
	env := replied("d1", "fp1")
	env.Shadow = true
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if err != nil {
		t.Fatal(err)
	}
	l := &listRun{pool, eng, tools, ch, id}
	l.ends(t, run.StatusOK, "0/0", "note=not_run/shadow assign=not_run/shadow label=not_run/shadow status=not_run/shadow tell=not_run/shadow", "")
}

// A change on its way when its core died is not made again, and the rest goes on.
func TestListInterrupted(t *testing.T) {
	l := startList(t, five(nil), allFive, nil)
	q, ctx := l.asked(t), tenant.Background()
	if tag, err := l.pool.Exec(ctx, `UPDATE drafts SET called_at = now() WHERE run_id = $1 AND step = 'label'`, l.id); err != nil || tag.RowsAffected() != 1 {
		t.Fatal(tag, err)
	}
	if err := l.eng.Resolve(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	l.ends(t, run.StatusPartial, "4/5", "note=done assign=done label=unknown status=done tell=done", "tracker.comment tracker.assign tracker.move chat.send", "check by hand")
}

// Stopped by a person after some of the changes: the rest is not made, and the same event does not make the first ones
// again.
func TestListStoppedAfterChanges(t *testing.T) {
	l := startList(t, five(nil), allFive, nil)
	l.asked(t)
	ctx := tenant.Background()
	if _, err := l.eng.Cancel(ctx, uuid.MustParse(l.id), "lead", "enough"); err != nil {
		t.Fatal(err)
	}
	l.ends(t, run.StatusCancelled, "2/5", "note=done assign=done label=not_run/stopped status=not_run/stopped tell=not_run/stopped", "tracker.comment tracker.assign", "enough")
	if id, dup, err := l.eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1")); err != nil || !dup || id != l.id {
		t.Errorf("the same delivery: %s %v %v", id, dup, err)
	}
	again, _, err := l.eng.Accept(ctx, "alert-triage", "triage", replied("d2", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, l.pool, again); status != run.StatusSkipped {
		t.Errorf("the same event delivered anew: %s", status)
	}
	if got := l.calls(); got != "tracker.comment tracker.assign" {
		t.Errorf("calls %s", got)
	}
}

func TestListAgentSwitchedOff(t *testing.T) {
	l := startList(t, five(nil), allFive, nil)
	l.asked(t)
	ctx := tenant.Background()
	if err := registry.Suspend(ctx, l.pool, "alert-triage", "", audit.Actor{Name: "owner"}, "wrong", false); err != nil {
		t.Fatal(err)
	}
	if n, err := l.eng.CancelWaits(ctx, "alert-triage", "", "owner"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	l.ends(t, run.StatusSuspended, "2/5", "note=done assign=done label=not_run/stopped status=not_run/stopped tell=not_run/stopped", "tracker.comment tracker.assign")
}

func TestListNoAnswerInTime(t *testing.T) {
	scn := five(nil)
	scn.SetActions(scn.Actions, &run.Approval{Timeout: run.Duration(time.Second)})
	l := startList(t, scn, allFive, nil)
	l.ends(t, run.StatusCancelled, "2/5", "note=done assign=done label=rejected status=rejected tell=rejected", "tracker.comment tracker.assign", "done 2 of 5")
}

// The key of one step is taken back while the question is open: the others are still asked about.
func TestListKeyTakenBack(t *testing.T) {
	l := startList(t, five(func(s []run.ActionStep) { s[4].Needs = []string{"label"} }), allFive, nil)
	q, ctx := l.asked(t), tenant.Background()
	const key = "00000000-0000-4000-a000-000000000001"
	take := func(step string, closed int) {
		t.Helper()
		if _, err := l.pool.Exec(ctx, `UPDATE drafts SET access_id = $3, bound = '{"system":"tracker"}' WHERE run_id = $1 AND step = $2`, l.id, step, key); err != nil {
			t.Fatal(err)
		}
		if n, err := l.eng.CancelConnectionWaits(ctx, []string{key}, "alice"); err != nil || n != closed {
			t.Fatalf("%s: closed %d, %v", step, n, err)
		}
	}
	take("label", 0)
	if got := l.steps(t); got != "note=done assign=done label=refused status=waiting tell=skipped/needs" {
		t.Fatalf("one key of two: %s", got)
	}
	take("status", 1)
	l.ends(t, run.StatusPartial, "2/5", "note=done assign=done label=refused status=refused tell=skipped/needs", "tracker.comment tracker.assign", "key of the connection was changed")
	if err := l.eng.Resolve(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, true); !errors.Is(err, run.ErrWaitClosed) && err == nil {
		t.Error("a closed question is answered")
	}
}

// A core dies at the start and at the end of a step of every change, and around the question; another ends the run.
// Whatever was marked is not made again, everything else is made once, and one question is asked.
func TestListTakeover(t *testing.T) {
	places := make(chan struct{}, 2) // each has two cores and their connections
	fns := []string{"tracker.comment", "tracker.assign", "tracker.label", "tracker.move", "chat.send"}
	for _, c := range []struct {
		stage run.State
		nth   int // which entry into the stage
	}{{run.Checking, 1}, {run.Executing, 1}, {run.Executing, 2}, {run.Approving, 1}, {run.Executing, 3}, {run.Executing, 5}, {run.Responding, 1}, {run.Recording, 1}} {
		for _, point := range []string{"begun", "done"} {
			t.Run(fmt.Sprintf("%s %d %s", c.stage, c.nth, point), func(t *testing.T) {
				t.Parallel()
				places <- struct{}{}
				t.Cleanup(func() { <-places })
				pool, ctx := newDB(t), tenant.Background()
				applyAgent(t, pool, five(nil))
				drv1, tools1, ch1, _ := stub.Set(&stub.Model{Outputs: []string{allFive}})
				one, g := namedCore(t, pool, "one", drv1, "", "")
				var seen atomic.Int32
				run.SetPause(one, func(s, p string) {
					if s == string(c.stage) && p == point && int(seen.Add(1)) == c.nth {
						_ = g.wait(context.Background())
					}
				})
				id, _, err := one.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
				if err != nil {
					t.Fatal(err)
				}
				answered := false
				answer := func(eng *run.Engine) {
					t.Helper()
					var wait, fp string
					waitFor(t, "the question", func() bool {
						return pool.QueryRow(ctx, `SELECT id::text, fingerprint FROM waits WHERE run_id = $1 AND state = 'open' AND asked_at IS NOT NULL`, id).Scan(&wait, &fp) == nil
					})
					if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
						t.Fatal(err)
					}
					answered = true
				}
				if c.stage == run.Executing && c.nth > 2 || c.stage == run.Responding || c.stage == run.Recording {
					answer(one)
				}
				g.came(t)
				ended := asleep(t, one)
				drv2, tools2, ch2, _ := stub.Set(&stub.Model{Outputs: []string{allFive}})
				two, _ := namedCore(t, pool, "two", drv2, "", "")
				takeOver(t, two, pool, 1)
				if !answered {
					answer(two)
				}
				status := waitDone(t, pool, id)
				close(g.out)
				drained(t, ended)

				want := run.StatusOK
				if c.stage == run.Executing && point == "done" {
					want = run.StatusPartial // the change was made and nobody knows: people look
				}
				l := &listRun{pool: pool, id: id}
				if status != want {
					t.Errorf("status %q, want %q: %s, %s", status, want, l.steps(t), runError(t, pool, id))
				}
				made := append(tools1.CallList(), tools2.CallList()...)
				for _, fn := range fns {
					if n := len(slices.DeleteFunc(slices.Clone(made), func(s string) bool { return s != "alert-triage/"+fn })); n != 1 {
						t.Errorf("%s was called %d times", fn, n)
					}
				}
				if n := count(t, pool, `SELECT count(*) FROM waits WHERE run_id = $1`, id); n != 1 {
					t.Errorf("%d questions", n)
				}
				if n := ch1.PostCount() + ch2.PostCount(); n != 1 {
					t.Errorf("%d answers", n)
				}
			})
		}
	}
}

// Stopped while a change is on its way: that one ends, the next is not made.
func TestListStoppedMidway(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyAgent(t, pool, five(nil))
	drv, tools, ch, _ := stub.Set(&stub.Model{Outputs: []string{allFive}})
	eng, g := namedCore(t, pool, "one", drv, string(run.Executing), "done")
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	g.came(t)
	res, err := eng.Cancel(ctx, uuid.MustParse(id), "lead", "enough")
	if err != nil || !res.Stopping {
		t.Fatalf("%+v %v", res, err)
	}
	if again, err := eng.Cancel(ctx, uuid.MustParse(id), "other", "me too"); err != nil || !again.Already || again.By != "lead" {
		t.Fatalf("a second stop: %+v %v", again, err)
	}
	close(g.out)
	l := &listRun{pool, eng, tools, ch, id}
	l.ends(t, run.StatusCancelled, "1/5", "note=done assign=not_run/stopped label=not_run/stopped status=not_run/stopped tell=not_run/stopped", "tracker.comment", "lead", "enough")
	if n := count(t, pool, `SELECT count(*) FROM deliveries WHERE run_id = $1`, id); n != 1 {
		t.Error("the event of a run that changed something may start it again")
	}
}

// Stopped before the first change left: nothing was done, the event may come again.
func TestListStoppedBeforeTheFirst(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyAgent(t, pool, five(nil))
	drv, tools, ch, _ := stub.Set(&stub.Model{Outputs: []string{allFive}})
	eng, g := namedCore(t, pool, "one", drv, string(run.Executing), "begun")
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	g.came(t)
	if res, err := eng.Cancel(ctx, uuid.MustParse(id), "lead", "enough"); err != nil || !res.Stopping {
		t.Fatalf("%+v %v", res, err)
	}
	close(g.out)
	l := &listRun{pool, eng, tools, ch, id}
	l.ends(t, run.StatusCancelled, "0/5", "note=not_run/stopped assign=not_run/stopped label=not_run/stopped status=not_run/stopped tell=not_run/stopped", "")
	if n := count(t, pool, `SELECT count(*) FROM deliveries WHERE run_id = $1`, id); n != 0 {
		t.Error("the event does not come again")
	}
}

func TestListLimit(t *testing.T) {
	pool, ctx := newDB(t), tenant.Background()
	applyAgent(t, pool, five(func(s []run.ActionStep) { s[2].Ask, s[3].Ask = false, false }))
	cfg := testConfig()
	cfg.MaxChanges = 3
	drv, tools, ch, _ := stub.Set(&stub.Model{Outputs: []string{allFive}})
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(context.WithoutCancel(ctx)) })
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	if err != nil {
		t.Fatal(err)
	}
	l := &listRun{pool, eng, tools, ch, id}
	l.ends(t, run.StatusPartial, "3/5", "note=done assign=done label=done status=refused tell=refused", "tracker.comment tracker.assign tracker.label", "at most 3 changes")
}

// Who answered and what they left out is in the audit.
// Each step says once how it ended: in the journal, in the numbers and in the record for the store.
func TestListTold(t *testing.T) {
	m := metrics.New("1", 20, []string{"balanced"})
	l := startList(t, five(func(s []run.ActionStep) { s[4].Needs = []string{"label"} }), allFive, func(l *listRun) {
		l.tools.Deny = map[string]error{"tracker.assign": fmt.Errorf("%w: no access", driver.ErrDenied)}
	}, func(c *run.Config) { c.Metrics = m })
	q, ctx := l.asked(t), tenant.Background()
	if err := l.eng.ResolveSteps(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	waitDone(t, l.pool, l.id)
	const ends = "assign=refused/ note=done/ label=declined/person tell=declined/needs status=done/"
	var got string
	if err := l.pool.QueryRow(ctx, `SELECT string_agg(data ->> 'id' || '=' || (data ->> 'state') || '/' || (data ->> 'reason'), ' ' ORDER BY id) FROM journal_events
		WHERE run_id = $1 AND kind = 'run.action' AND agent = 'alert-triage' AND scenario = 'triage' AND data ->> 'function' <> ''`, l.id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != ends {
		t.Errorf("events %s\nwant   %s", got, ends)
	}
	w := httptest.NewRecorder()
	waitFor(t, "the numbers", func() bool {
		w = httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return strings.Contains(w.Body.String(), "charter_run_changes_total")
	})
	for _, s := range []string{`{state="done"} 2`, `{state="refused"} 1`, `{state="declined"} 2`} {
		if !strings.Contains(w.Body.String(), "charter_run_changes_total"+s+"\n") {
			t.Errorf("no %s among the numbers", s)
		}
	}
	var rec struct {
		Done    int             `json:"agentic.run.changes_done"`
		Total   int             `json:"agentic.run.changes_total"`
		Actions []run.ActionEnd `json:"agentic.run.actions"`
	}
	var raw []byte
	if err := l.pool.QueryRow(ctx, `SELECT record FROM journal_outbox WHERE run_id = $1`, l.id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Done != 2 || rec.Total != 3 || len(rec.Actions) != 5 || rec.Actions[2] != (run.ActionEnd{ID: "label", Function: "tracker.label", State: run.StepDeclined, Reason: run.WhyPerson}) {
		t.Errorf("the record: %+v", rec)
	}
}

func TestListAnswerInAudit(t *testing.T) {
	l := startList(t, five(nil), allFive, nil)
	q, ctx := l.asked(t), tenant.Background()
	if err := l.eng.ResolveAsPerson(ctx, q.WaitID, run.Approver{Name: "alice", Account: people["alice"], Steps: []string{"label", "tell"}}, q.Fingerprint, true, true); err != nil {
		t.Fatal(err)
	}
	var by uuid.UUID
	var details string
	if err := l.pool.QueryRow(ctx, `SELECT actor_account, details::text FROM audit_log WHERE action = 'wait.answer' AND target = $1`, q.WaitID).Scan(&by, &details); err != nil {
		t.Fatal(err)
	}
	if by != people["alice"] || !strings.Contains(details, `"declined": ["status"]`) || !strings.Contains(details, `"steps": ["label", "tell"]`) || !strings.Contains(details, `"answer": "yes"`) {
		t.Errorf("%s: %s", by, details)
	}
	waitDone(t, l.pool, l.id)
}

const talkative = `answer {{ .output.note.n }}{{ with .action }} {{ .state }}{{ end }}{{ define "done" }}did {{ .action.input.n }} by {{ .action.by }}{{ end }}{{ define "rejected" }}no by {{ .action.by }}{{ end }}`

// One action in the list tells of itself as one always did: the blocks of the template and .action.
func TestListOfOneAnswersAsBefore(t *testing.T) {
	one := func(ask bool) run.Scenario {
		scn := five(nil)
		scn.Template = talkative
		scn.SetActions([]run.ActionStep{{ID: "note", Title: "Write a note", Function: "tracker.comment", Input: "note", Ask: ask}}, nil)
		return scn
	}
	says := func(l *listRun, status, want string) {
		t.Helper()
		if got := waitDone(t, l.pool, l.id); got != status {
			t.Errorf("status %s", got)
		}
		if last, _ := l.ch.LastPost(); last.Text != want {
			t.Errorf("people read %q, want %q", last.Text, want)
		}
	}
	says(startList(t, one(false), allFive, nil), run.StatusOK, "answer 1 done")
	for yes, want := range map[bool]string{true: "did 1 by lead", false: "no by lead"} {
		l := startList(t, one(true), allFive, nil)
		q := l.asked(t)
		if err := l.eng.Resolve(tenant.Background(), q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, yes); err != nil {
			t.Fatal(err)
		}
		if len(q.Steps) != 0 || !strings.Contains(string(q.Action), `"n"`) || strings.HasPrefix(string(q.Action), "[") {
			t.Errorf("one action is asked about in another way: %s %+v", q.Action, q.Steps)
		}
		says(l, map[bool]string{true: run.StatusOK, false: run.StatusCancelled}[yes], want)
	}
}

// A template may speak of the steps itself, and then nothing is added to it.
func TestListTemplate(t *testing.T) {
	scn := five(func(s []run.ActionStep) { s[2].Ask, s[3].Ask = false, false })
	scn.Template = `{{ .changes.done }}/{{ .changes.total }}: {{ .steps.label.title }} {{ .steps.label.state }}, {{ .steps.note.result.key }} {{ .steps.note.input.n }}`
	l := startList(t, scn, allFive, func(l *listRun) {
		l.tools.Results = map[string]string{"tracker.comment": `{"key":"OPS-7"}`}
		l.tools.Failures = map[string][]error{"tracker.label": {&driver.ToolError{Text: "no"}}}
	})
	waitDone(t, l.pool, l.id)
	if last, _ := l.ch.LastPost(); last.Text != "4/5: Set the label refused, OPS-7 1" {
		t.Errorf("people read %q", last.Text)
	}
	scn.Template = `plain`
	l = startList(t, scn, allFive, func(l *listRun) {
		l.tools.Failures = map[string][]error{"tracker.label": {&driver.ToolError{Text: "no"}}}
	})
	waitDone(t, l.pool, l.id)
	if last, _ := l.ch.LastPost(); !strings.HasPrefix(last.Text, "plain\n\n") || !strings.Contains(last.Text, "done 4 of 5") {
		t.Errorf("people read %q", last.Text)
	}
}

// A yes from a chat to some of the steps, with what the chat is told of the rest.
func TestListFromAChat(t *testing.T) {
	l := startList(t, five(func(s []run.ActionStep) { s[4].Needs = []string{"status"} }), allFive, nil)
	q, ctx := l.asked(t), tenant.Background()
	seen, err := l.eng.Preview(ctx, q.WaitID, []string{"label", "tell"})
	if err != nil || seen[2].State != driver.StepWaiting || seen[4].Why != `left out with "Change the status"` {
		t.Fatalf("%v %+v", err, seen)
	}
	if err := l.eng.ResolveSteps(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, []string{"label", "tell"}); !errors.Is(err, driver.ErrStepsChanged) {
		t.Errorf("what the chat did not show: %v", err)
	}
	if err := l.eng.ResolveSteps(ctx, q.WaitID, driver.Person{ID: "lead", Login: "lead"}, q.Fingerprint, []string{"label"}); err != nil {
		t.Fatal(err)
	}
	l.ends(t, run.StatusOK, "3/3", "note=done assign=done label=done status=declined/person tell=declined/needs", "tracker.comment tracker.assign tracker.label")
}
