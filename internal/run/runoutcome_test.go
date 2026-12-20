package run_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

var triageOutcomes = []run.Outcome{
	{ID: "ticket_created", Label: "Ticket created", Polarity: "positive"},
	{ID: "refused", Label: "Refused", Polarity: "negative"},
}

type runResult struct {
	declared                  bool
	id, polarity, source, eff *string
	history                   []string // outcome/source/accepted
}

func result(t *testing.T, pool *pgxpool.Pool, id string) runResult {
	t.Helper()
	ctx := tenant.Background()
	var r runResult
	if err := pool.QueryRow(ctx, `SELECT outcomes_declared, outcome_id, outcome_polarity, outcome_source, eff_polarity FROM runs WHERE id = $1`, id).
		Scan(&r.declared, &r.id, &r.polarity, &r.source, &r.eff); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT outcome || '/' || source || '/' || accepted FROM run_outcomes WHERE run_id = $1 ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		r.history = append(r.history, h)
	}
	return r
}

func ptr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// Story 3, scenario 1: a successful action sets the result its scenario names; the result stays when
// the answer then fails to reach people.
func TestActionOutcome(t *testing.T) {
	pool := newDB(t)
	scn := actNow()
	scn.Outcomes, scn.ActionOutcome = triageOutcomes, "ticket_created"
	applyAgent(t, pool, scn)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ch.PostErr = errors.New("chat is down")

	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	// the answer keeps failing and is retried: the run waits in responding, its result stands
	waitFor(t, "the answer retried", func() bool {
		var state string
		_ = pool.QueryRow(tenant.Background(), `SELECT state FROM runs WHERE id = $1`, id).Scan(&state)
		return state == string(run.Responding) && ch.PostCount() == 0
	})
	r := result(t, pool, id)
	if !r.declared || ptr(r.id) != "ticket_created" || ptr(r.polarity) != "positive" || ptr(r.source) != "action" || ptr(r.eff) != "positive" ||
		len(r.history) != 1 || r.history[0] != "ticket_created/action/true" {
		t.Fatalf("result %+v id %s source %s eff %s", r, ptr(r.id), ptr(r.source), ptr(r.eff))
	}
}

// A scenario without results: none is declared and none is set, even when its action runs.
func TestNoOutcomesDeclared(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, actNow())
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	if r := result(t, pool, id); r.declared || r.id != nil || r.eff != nil || len(r.history) != 0 {
		t.Fatalf("result %+v", r)
	}
}

// Story 3, scenario 2: a transition with an outcome sets it on its run, source "transition"; a
// transition without one declares no results.
func TestTransitionOutcome(t *testing.T) {
	for _, named := range []bool{true, false} {
		pool := newDB(t)
		p := transitionPackage()
		scn := p.Scenarios[run.TransitionPrefix+"review"]
		if named {
			scn.Transition.Outcome = "ticket_created"
			scn.Outcomes = triageOutcomes[:1]
		}
		p.Scenarios[run.TransitionPrefix+"review"] = scn
		applyPackage(t, pool, "1.0.0", p)
		eng, tools, _, _ := startEngine(t, pool, &stub.Model{})
		tools.Results = map[string]string{"platform.open_request": `{"artifacts":[]}`}
		ctx := tenant.Background()
		obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", map[string]any{"team": "sre"}, as("alice"))
		if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}}, as("alice")); err != nil {
			t.Fatal(err)
		}
		v := fill(t, eng, obj.ID, 0)
		runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
		if err != nil {
			t.Fatal(err)
		}
		var w run.WaitView
		opened := waitEvent(t, eng, obj.ID, "wait.opened")
		if err := json.Unmarshal(opened.Data, &w); err != nil {
			t.Fatal(err)
		}
		if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
			t.Fatal(err)
		}
		if status := waitDone(t, pool, runID); status != run.StatusOK {
			t.Fatalf("status %s", status)
		}
		r := result(t, pool, runID)
		if named && (!r.declared || ptr(r.id) != "ticket_created" || ptr(r.source) != "transition" || ptr(r.eff) != "positive") {
			t.Fatalf("named: %+v %s %s", r, ptr(r.id), ptr(r.source))
		}
		if !named && (r.declared || r.id != nil) {
			t.Fatalf("without an outcome: %+v", r)
		}
	}
}

// An action wins over a transition and over the words of the agent; at equal trust the last one wins;
// the loser is kept as not accepted. Two results written at once leave the effective polarity right.
func TestOutcomeOrder(t *testing.T) {
	pool := newDB(t)
	scn := actNow()
	scn.Outcomes = triageOutcomes
	applyAgent(t, pool, scn)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"Disk full"}`}})
	ctx := tenant.Background()
	id, _, _ := eng.Accept(ctx, "alert-triage", "triage", replied("d1", "fp1"))
	waitDone(t, pool, id)

	set := func(o run.Outcome, source string) {
		t.Helper()
		if err := run.SetOutcomeForTest(ctx, pool, id, o, source); err != nil {
			t.Fatal(err)
		}
	}
	pos, neg := triageOutcomes[0], triageOutcomes[1]
	set(pos, run.SourceAgent)
	set(neg, run.SourceTransition) // stronger: wins
	set(pos, run.SourceAgent)      // weaker: kept as not accepted
	set(pos, run.SourceAction)     // strongest: wins
	set(neg, run.SourceAction)     // equal: the last one wins
	r := result(t, pool, id)
	want := []string{"ticket_created/agent/true", "refused/transition/true", "ticket_created/agent/false", "ticket_created/action/true", "refused/action/true"}
	if ptr(r.id) != "refused" || ptr(r.source) != "action" || ptr(r.eff) != "negative" || len(r.history) != len(want) {
		t.Fatalf("result %s/%s eff %s history %v", ptr(r.id), ptr(r.source), ptr(r.eff), r.history)
	}
	for i := range want {
		if r.history[i] != want[i] {
			t.Fatalf("history %v, want %v", r.history, want)
		}
	}

	// at once: an action and the words of the agent; the action stands whichever commits first
	id2, _, _ := eng.Accept(ctx, "alert-triage", "triage", replied("d2", "fp2"))
	waitDone(t, pool, id2)
	var wg sync.WaitGroup
	for _, c := range []struct {
		o      run.Outcome
		source string
	}{{pos, run.SourceAction}, {neg, run.SourceAgent}, {neg, run.SourceAgent}, {neg, run.SourceAgent}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := run.SetOutcomeForTest(ctx, pool, id2, c.o, c.source); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if r := result(t, pool, id2); ptr(r.id) != "ticket_created" || ptr(r.eff) != "positive" || len(r.history) != 4 {
		t.Fatalf("at once: %s eff %s history %v", ptr(r.id), ptr(r.eff), r.history)
	}
}
