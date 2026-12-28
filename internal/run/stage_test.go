package run_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

// stageRow is a row of a stage in run_steps.
type stageRow struct {
	State, Status, Error string
	Outcome              *string
	Entry, Attempt       int
	Started              time.Time
	Finished             *time.Time
}

func (s stageRow) String() string {
	out := "-"
	if s.Outcome != nil {
		out = *s.Outcome
	}
	return s.State + "/" + s.Status + "/" + out
}

func stages(t *testing.T, pool *pgxpool.Pool, id string) []stageRow {
	t.Helper()
	rows, err := pool.Query(tenant.Background(), `
		SELECT state, status, error, outcome, entry, attempt, started_at, finished_at
		FROM run_steps WHERE run_id = $1 AND kind = 'stage' ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []stageRow
	for rows.Next() {
		var s stageRow
		if err := rows.Scan(&s.State, &s.Status, &s.Error, &s.Outcome, &s.Entry, &s.Attempt, &s.Started, &s.Finished); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func path(rows []stageRow) string {
	var p []string
	for _, r := range rows {
		p = append(p, r.String())
	}
	return strings.Join(p, " ")
}

// nowRetry repeats a failed step at once.
type nowRetry struct{}

func (nowRetry) NextRetry(*rivertype.JobRow) time.Time { return time.Now() }

func startWithConfig(t *testing.T, pool *pgxpool.Pool, model *stub.Model, cfg run.Config) (*run.Engine, *stub.Tools, *stub.Channel) {
	t.Helper()
	drv, tools, ch, _ := stub.Set(model)
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng, tools, ch
}

// A run lives in one row per stage, from entering it to leaving it; the closed row names the next stage.
func TestStageRowsOfARun(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Block: true}
	eng, _, _, _ := startEngine(t, pool, model)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))

	// while the model works, its stage is open: no end, no next stage
	waitFor(t, "model called", func() bool { return model.CallCount() == 1 })
	rows := stages(t, pool, id)
	last := rows[len(rows)-1]
	if last.State != "model" || last.Status != "running" || last.Finished != nil || last.Outcome != nil {
		t.Fatalf("open stage %s finished %v", last, last.Finished)
	}
	ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
	defer cancel()
	_ = eng.StopAndCancel(ctx) // the cancelled attempt is interrupted, the next engine repeats it
	eng, _, _, _ = startEngine(t, pool, model)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	rows = stages(t, pool, id)
	want := "accepted/ok/filtering filtering/ok/preparing preparing/ok/model model/interrupted/- " +
		"model/ok/validating validating/ok/checking checking/ok/responding responding/ok/recording recording/ok/done"
	if path(rows) != want {
		t.Fatalf("stages\n got %s\nwant %s", path(rows), want)
	}
	for i, r := range rows {
		if r.Finished == nil {
			t.Fatalf("%s without an end", r)
		}
		// a stage starts when the run enters it: when the stage before it closed
		if i > 0 && rows[i-1].Outcome != nil && !r.Started.Equal(*rows[i-1].Finished) {
			t.Fatalf("%s started %v, the stage before ended %v", r, r.Started, *rows[i-1].Finished)
		}
	}
	if rows[3].Entry != 1 || rows[4].Entry != 1 {
		t.Fatalf("the repeated attempt is another entry: %d, %d", rows[3].Entry, rows[4].Entry)
	}
	var trigger string
	var steps int
	var changed bool
	if err := pool.QueryRow(tenant.Background(), `SELECT trigger_type, steps, state_changed_at >= started_at FROM runs WHERE id = $1`, id).
		Scan(&trigger, &steps, &changed); err != nil || trigger != "event" || steps != 3 || !changed { // a call, the delivery, its message
		t.Fatalf("summary of the run: trigger %q, steps %d, state changed after start %v, %v", trigger, steps, changed, err)
	}
	// the old contract sees the closed stages only
	var old int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND outcome IS NOT NULL`, id).Scan(&old)
	if old != 8 {
		t.Fatalf("closed stages %d", old)
	}
}

// An answer that fails validation goes back to the model: the check failed, the model runs a second entry.
func TestStageRowsAfterValidation(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{}`, `{"verdict":"noise"}`}})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	rows := stages(t, pool, id)
	var got []string
	for _, r := range rows {
		if r.State == "model" || r.State == "validating" {
			got = append(got, r.String()+"#"+string(rune('0'+r.Entry)))
		}
	}
	if strings.Join(got, " ") != "model/ok/validating#1 validating/failed/model#1 model/ok/validating#2 validating/ok/checking#2" {
		t.Fatalf("stages %s", strings.Join(got, " "))
	}
	for _, r := range rows {
		if r.State == "validating" && r.Status == "failed" && !strings.Contains(r.Error, "verdict") {
			t.Fatalf("failed check without its error: %q", r.Error)
		}
	}
}

// An error River repeats closes the stage failed without a next stage; the repeat opens a row of the
// same entry. The error of the run is masked.
func TestStageRowsOnRetry(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	const key = "sk-canary-0123456789"
	model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Errors: []error{errors.New("gateway said " + key)}}
	cfg := testConfig()
	cfg.RetryPolicy, cfg.Masker = nowRetry{}, secret.NewSet([]string{key})
	eng, _, _ := startWithConfig(t, pool, model, cfg)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	waitDone(t, pool, id)
	var m []stageRow
	for _, r := range stages(t, pool, id) {
		if r.State == "model" {
			m = append(m, r)
		}
	}
	if len(m) != 2 || m[0].Status != "failed" || m[0].Outcome != nil || m[0].Entry != 1 || m[0].Attempt != 1 ||
		m[1].Status != "ok" || m[1].Entry != 1 || m[1].Attempt != 2 {
		t.Fatalf("modeling rows %v", m)
	}
	if m[0].Error != "gateway said [masked]" {
		t.Fatalf("error of the failed attempt %q", m[0].Error)
	}
}

// The error of a run is masked once, where the run takes it.
func TestRunErrorMasked(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	const key = "tok-canary-0123456789"
	cfg := testConfig()
	cfg.Masker = secret.NewSet([]string{key})
	eng, tools, _ := startWithConfig(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}}, cfg)
	tools.Failures = map[string][]error{"jira.create_issue": {&driver.ToolError{Text: "bad token " + key}}}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); strings.Contains(e, key) || !strings.Contains(e, "[masked]") {
		t.Fatalf("run error %q", e)
	}
	for _, r := range stages(t, pool, id) {
		if strings.Contains(r.Error, key) {
			t.Fatalf("stage error %q", r.Error)
		}
	}
}

// The approval stage is one row while the run waits, closed by the decision; the wait is counted.
func TestStageRowOfApproval(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, act)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, wait, fp := waitApproval(t, eng, ch)
	time.Sleep(300 * time.Millisecond) // the job of the stage ended, the run waits without it
	rows := stages(t, pool, id)
	if last := rows[len(rows)-1]; last.State != "approving" || last.Status != "running" {
		t.Fatalf("waiting stage %s", last)
	}
	if err := eng.Resolve(ctx, wait, driver.Person{ID: "lead", Login: "lead"}, fp, true); err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	var approving []stageRow
	for _, r := range stages(t, pool, id) {
		if r.State == "approving" {
			approving = append(approving, r)
		}
	}
	if len(approving) != 1 || approving[0].String() != "approving/ok/executing" {
		t.Fatalf("approving rows %v", approving)
	}
	var waitMS, want int64
	if err := pool.QueryRow(ctx, `
		SELECT r.wait_ms, (SELECT (extract(epoch FROM w.resolved_at - w.created_at) * 1000)::bigint FROM waits w WHERE w.run_id = r.id)
		FROM runs r WHERE r.id = $1`, id).Scan(&waitMS, &want); err != nil {
		t.Fatal(err)
	}
	if waitMS != want || waitMS < 300 {
		t.Fatalf("wait_ms %d, the wait took %d", waitMS, want)
	}
}

// A run without an open row – recorded before the journal, or left by a crashed process – goes on:
// the stage left open by a crash is interrupted with its steps, a stage without a row is recorded closed.
func TestStageRowsAfterUpgradeAndCrash(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	idle, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	inFlight, _, _ := idle.Accept(ctx, "alert-triage", "triage", envelope("d1", "fp1"))
	crashed, _, _ := idle.Accept(ctx, "alert-triage", "triage", envelope("d2", "fp2"))
	exec(t, pool, `DELETE FROM run_steps WHERE run_id = $1`, inFlight)
	// the attempt of another process: its stage and a call still open
	exec(t, pool, `UPDATE run_steps SET attempt = 0, job_attempt = 0 WHERE run_id = $1`, crashed)
	exec(t, pool, `INSERT INTO run_steps (run_id, state, attempt, kind, parent_seq, status, started_at, finished_at)
		SELECT run_id, state, 0, 'model_call', seq, 'running', now(), NULL FROM run_steps WHERE run_id = $1`, crashed)
	// one open stage per run
	if _, err := pool.Exec(ctx, `INSERT INTO run_steps (run_id, state, attempt, status, started_at, finished_at)
		VALUES ($1, 'accepted', 0, 'running', now(), NULL)`, crashed); err == nil {
		t.Fatal("a second open stage was accepted")
	}

	startEngine(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	waitDone(t, pool, inFlight)
	waitDone(t, pool, crashed)
	if p := path(stages(t, pool, inFlight)); !strings.HasPrefix(p, "accepted/ok/filtering filtering/ok/preparing") {
		t.Fatalf("run in flight %s", p)
	}
	if p := path(stages(t, pool, crashed)); !strings.HasPrefix(p, "accepted/interrupted/- accepted/ok/filtering filtering/ok/preparing") {
		t.Fatalf("crashed run %s", p)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM run_steps WHERE run_id = $1 AND kind = 'model_call'`, crashed).Scan(&status); err != nil || status != "interrupted" {
		t.Fatalf("call of the crashed attempt %q %v", status, err)
	}
}

// A ref no server serves fails the run at once: one attempt of the stage, not five, and the step of the
// model got the scope of the loop.
func TestNotConnectedOneAttempt(t *testing.T) {
	pool := newDB(t)
	scn := advise
	scn.Tools = []string{"jira.get_issue"}
	applyAgent(t, pool, scn)
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, tools, _ := startWithConfig(t, pool, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}}, cfg)
	tools.ListErr = fmt.Errorf("jira.get_issue: %w", driver.ErrNotConnected)
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", envelope("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "tool is not connected in this installation") {
		t.Fatalf("error %q", e)
	}
	n := 0
	for _, r := range stages(t, pool, id) {
		if r.State == "model" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("model stage rows %d, want 1", n)
	}
	sc := tools.ScopeList()
	if len(sc) != 1 || sc[0].Via != driver.ViaLoop || sc[0].Entry != 1 || sc[0].Attempt != 1 || sc[0].State != "model" ||
		sc[0].RunID != id || sc[0].StageSeq == 0 || sc[0].Declared[0] != "jira.get_issue" {
		t.Fatalf("scope %+v", sc)
	}
}
