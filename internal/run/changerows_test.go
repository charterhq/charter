package run_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

func TestPlanRows(t *testing.T) {
	pool, ctx := testdb.New(t), tenant.Background()
	owner := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	version := uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO agents (name, team, owner_id) VALUES ('sorter', 't', $1)`, []any{owner}},
		{`INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at) VALUES ($1, 'sorter', '1.0.0', 'sha', 'd', '{}', now())`, []any{version}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	newRun := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, state, received_at) VALUES ($1, $2, 'sorter', 'sort', 'c', '{}', 'executing', now())`, id, version); err != nil {
			t.Fatal(err)
		}
		return id
	}
	in := func(f func(tx pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return f(tx) })
	}
	read := func(id uuid.UUID, scn run.Scenario, past bool) []run.ChangeRow {
		t.Helper()
		rows, err := run.ReadPlan(ctx, pool, id, scn, past)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	three := []run.ChangeRow{
		{PlanStep: run.PlanStep{ID: "note", State: run.StepPlanned}, Function: "tracker.comment", Action: json.RawMessage(`{"n": 1}`), Fingerprint: "f1"},
		{PlanStep: run.PlanStep{ID: "label", State: run.StepSkipped, Reason: run.WhyCondition}, Function: "tracker.add_label"},
		{PlanStep: run.PlanStep{ID: "tell", State: run.StepPlanned, Ask: true, Important: true, Needs: []string{"note"}}, Function: "chat.send", Action: json.RawMessage(`{}`), Fingerprint: "f3"},
	}
	var scn run.Scenario
	scn.Autonomy = "act"
	scn.SetActions([]run.ActionStep{{ID: "note"}, {ID: "label"}, {ID: "tell"}}, nil)

	id := newRun()
	if rows := read(id, scn, true); len(rows) != 0 {
		t.Fatalf("a plan before it is written: %+v", rows)
	}
	for range 2 { // the second core writes the same plan
		if err := in(func(tx pgx.Tx) error { return run.WritePlan(ctx, tx, id, "alice", three) }); err != nil {
			t.Fatal(err)
		}
	}
	rows := read(id, scn, true)
	if len(rows) != 3 || run.States(run.PlanOf(rows)) != "note=planned label=skipped/condition tell=planned" || !rows[2].Ask || !rows[2].Important ||
		len(rows[2].Needs) != 1 || rows[0].Function != "tracker.comment" || rows[0].Draft != run.ChangeID(id, "note") {
		t.Fatalf("read back: %+v", rows)
	}

	now := run.PlanOf(rows)
	now[0].State = run.StepRefused
	if move, _ := run.Next(now, false); move != run.MoveFinish {
		t.Fatalf("what goes next: %s", move)
	}
	if err := in(func(tx pgx.Tx) error { return run.SavePlan(ctx, tx, rows, now) }); err != nil {
		t.Fatal(err)
	}
	if got := run.States(run.PlanOf(read(id, scn, true))); got != "note=refused label=skipped/condition tell=skipped/needs" {
		t.Fatalf("saved: %s", got)
	}
	now[0].State = run.StepDone
	if err := in(func(tx pgx.Tx) error { return run.SavePlan(ctx, tx, rows, now) }); err == nil {
		t.Fatal("a step that ended ends another way")
	}

	// marked and cut: unknown to whoever takes the run, still on its way to whoever looks
	id = newRun()
	if err := in(func(tx pgx.Tx) error { return run.WritePlan(ctx, tx, id, "alice", three) }); err != nil {
		t.Fatal(err)
	}
	mark := func(q string, args ...any) {
		t.Helper()
		if tag, err := pool.Exec(ctx, q, args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%v %v", tag, err)
		}
	}
	mark(`UPDATE drafts SET called_at = now() WHERE id = $1`, run.ChangeID(id, "note"))
	if got := read(id, scn, true)[0].State; got != run.StepUnknown {
		t.Errorf("cut after the mark: %s", got)
	}
	if got := read(id, scn, false)[0].State; got != run.StepPlanned {
		t.Errorf("on its way: %s", got)
	}
	// an earlier core made the change and knows no state
	mark(`UPDATE drafts SET result = '{}' WHERE id = $1`, run.ChangeID(id, "note"))
	if got := read(id, scn, true)[0].State; got != run.StepDone {
		t.Errorf("made by an earlier core: %s", got)
	}

	// the row of an earlier core is the only step, also beside the plan of a new one
	single := run.Scenario{Autonomy: "act", Action: "tracker.comment", Approval: &run.Approval{}}
	id = newRun()
	if err := in(func(tx pgx.Tx) error {
		return run.WritePlan(ctx, tx, id, "alice", []run.ChangeRow{{PlanStep: run.PlanStep{ID: run.SingleAction, State: run.StepPlanned, Ask: true}, Function: "tracker.comment", Action: json.RawMessage(`{}`)}})
	}); err != nil {
		t.Fatal(err)
	}
	earlier := uuid.New()
	mark(`INSERT INTO drafts (id, run_id, action, fingerprint, approved_kind) VALUES ($1, $2, '{}', 'f', 'person')`, earlier, id)
	if rows := read(id, single, true); len(rows) != 1 || rows[0].Draft != earlier || !rows[0].Approved || rows[0].State != run.StepPlanned || rows[0].Function != "tracker.comment" {
		t.Errorf("the draft of an earlier core: %+v", rows)
	}
	// of a list of several it could carry out nothing: its row is passed over, whatever plan is beside it
	id = newRun()
	mark(`INSERT INTO drafts (id, run_id, action, fingerprint, called_at) VALUES ($1, $2, '{}', 'f', now())`, uuid.New(), id)
	if rows := read(id, scn, true); len(rows) != 0 {
		t.Errorf("an earlier core before a list: %+v", rows)
	}
	if err := in(func(tx pgx.Tx) error { return run.WritePlan(ctx, tx, id, "alice", three) }); err != nil {
		t.Fatal(err)
	}
	if got := run.States(run.PlanOf(read(id, scn, true))); got != "note=planned label=skipped/condition tell=planned" {
		t.Errorf("a plan beside the row of an earlier core: %s", got)
	}
}
