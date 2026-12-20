package journal_test

import (
	"math"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
)

// result marks a run of the stand with what S3a writes: results declared, the current result, the
// effective polarity, a shadow run, the trigger and the cost.
type result struct {
	declared             bool
	outcome, source, eff string
	shadow               bool
	trigger              string
	cost                 float64
	unknown              bool
}

func (s *stand) result(id string, r result) {
	s.t.Helper()
	null := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	if r.trigger == "" {
		r.trigger = "event"
	}
	if _, err := s.pool.Exec(tenant.Background(), `
		UPDATE runs SET outcomes_declared = $2, outcome_id = $3, outcome_polarity = $5, outcome_source = $4, eff_polarity = $5,
		       shadow = $6, trigger_type = $7, cost = $8, cost_unknown = $9
		WHERE id = $1::uuid`, id, r.declared, null(r.outcome), null(r.source), null(r.eff), r.shadow, r.trigger, r.cost, r.unknown); err != nil {
		s.t.Fatal(err)
	}
}

// SC-003: all nine categories, the base of the benefit by its three conditions, the share of positive
// runs, the cost of the benefit and of a positive run, the share without a result – against the
// database, shadow runs and turns of a conversation included.
func TestBenefit(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	j := journal.New(s.pool, journal.Options{RescueAfter: 10 * time.Minute})
	if _, err := registry.Apply(ctx, s.pool, registry.Agent{Name: "delta", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	// alpha declares results
	pos1 := s.add(run{})
	s.result(pos1, result{declared: true, outcome: "done", source: "action", eff: "positive", cost: 0.10})
	pos2 := s.add(run{Status: "failed"}) // the result of an action counts whatever the status
	s.result(pos2, result{declared: true, outcome: "done", source: "action", eff: "positive", cost: 0.20})
	posUnknown := s.add(run{})
	s.result(posUnknown, result{declared: true, outcome: "done", source: "transition", eff: "positive", cost: 0.05, unknown: true})
	neg := s.add(run{})
	s.result(neg, result{declared: true, outcome: "refused", source: "action", eff: "negative", cost: 0.01})
	neutral := s.add(run{})
	s.result(neutral, result{declared: true, outcome: "handed", source: "action", eff: "neutral", cost: 0.01})
	noOutcome := s.add(run{})
	s.result(noOutcome, result{declared: true, cost: 0.02})
	shadow := s.add(run{}) // a shadow: in the cost of the benefit, out of its base
	s.result(shadow, result{declared: true, outcome: "done", source: "action", eff: "positive", shadow: true, cost: 0.40})
	turn := s.add(run{}) // a turn of a conversation without a polarity: out of the base
	s.result(turn, result{declared: true, trigger: "message", cost: 0.03})
	failed := s.add(run{Status: "failed"})
	s.result(failed, result{declared: true, cost: 0.04})
	skipped := s.add(run{Status: "skipped"})
	s.result(skipped, result{declared: true, cost: 9})
	running := s.add(run{State: "working"})
	s.result(running, result{declared: true, cost: 7})
	stuck := s.add(run{State: "working", StateChangedAgo: 2 * time.Hour})
	s.result(stuck, result{declared: true})
	// beta declares none
	undeclared := s.add(run{Agent: "beta"})
	s.result(undeclared, result{cost: 1})
	// delta declares results, but none of its runs here does
	other := s.add(run{Agent: "delta"})
	s.result(other, result{cost: 2})

	f, err := j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=24h"), Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range f.Runs {
		got[r.ID] = r.Category
	}
	for id, want := range map[string]string{pos1: "positive", pos2: "positive", neg: "negative", neutral: "neutral", noOutcome: "no_outcome",
		turn: "conversation", failed: "failed", running: "running", stuck: "stuck", undeclared: "undeclared", skipped: "failed"} {
		if got[id] != want {
			t.Errorf("category of %s: %s, want %s", id, got[id], want)
		}
	}

	st, err := j.For(everything).Stats(ctx, filter(t, "period=24h"))
	if err != nil {
		t.Fatal(err)
	}
	w := st.Window
	// the base: pos1, pos2, posUnknown, neg, neutral, noOutcome; not the shadow, the turn, failed without
	// a result... failed is in the base: finished, declared, not a turn
	base := []string{pos1, pos2, posUnknown, neg, neutral, noOutcome, failed}
	if w.BenefitBase != int64(len(base)) || w.Positive != 3 || w.NoOutcome != 2 || w.PositiveKnown != 2 || math.Abs(w.PositiveCost-0.30) > 1e-9 {
		t.Fatalf("base %d positive %d no outcome %d known %d cost %.2f", w.BenefitBase, w.Positive, w.NoOutcome, w.PositiveKnown, w.PositiveCost)
	}
	// the cost of the benefit: alpha's finished runs but skipped (the shadow in, the running out), its
	// positive runs of the base; beta and delta out
	alphaCost := 0.10 + 0.20 + 0.05 + 0.01 + 0.01 + 0.02 + 0.40 + 0.03 + 0.04
	if math.Abs(w.DeclaredCost-alphaCost) > 1e-9 || w.DeclaredPositive != 3 || w.DeclaredBase != int64(len(base)) {
		t.Fatalf("declared cost %.2f positive %d base %d", w.DeclaredCost, w.DeclaredPositive, w.DeclaredBase)
	}
	// against the database
	var dbBase, dbPos int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE b), count(*) FILTER (WHERE b AND eff_polarity = 'positive') FROM (
			SELECT eff_polarity, state = 'done' AND status NOT IN ('skipped', 'suspended') AND NOT shadow
			       AND (eff_polarity IS NOT NULL OR outcomes_declared) AND (trigger_type <> 'message' OR eff_polarity IS NOT NULL) AS b
			FROM runs WHERE received_at >= now() - interval '24 hours') x`).Scan(&dbBase, &dbPos); err != nil || dbBase != w.BenefitBase || dbPos != w.Positive {
		t.Fatalf("database base %d positive %d, %v", dbBase, dbPos, err)
	}

	// filters: the server gives the numbers; agents with results come from the runs under the filter
	if st, err = j.For(everything).Stats(ctx, filter(t, "period=24h&agent=beta")); err != nil || st.Window.DeclaredCost != 0 || st.Window.DeclaredPositive != 0 {
		t.Fatalf("beta: %+v %v", st.Window, err)
	}
	if st, err = j.For(everything).Stats(ctx, filter(t, "period=24h&polarity=positive")); err != nil || st.Window.Runs != 4 || st.Window.Positive != 3 {
		t.Fatalf("positive: %+v %v", st.Window, err)
	}
}

// The fields of a result filter, keep and exclude; a run without a result is not excluded by one.
func TestOutcomeFilters(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	a := s.add(run{})
	s.result(a, result{declared: true, outcome: "done", source: "action", eff: "positive"})
	b := s.add(run{})
	s.result(b, result{declared: true, outcome: "refused", source: "transition", eff: "negative"})
	c := s.add(run{})
	s.result(c, result{declared: true})
	for q, want := range map[string][]string{
		"polarity=positive":            {a},
		"polarity!=positive":           {b, c},
		"outcome=done,refused":         {a, b},
		"outcome!=refused":             {a, c},
		"outcome_source=transition":    {b},
		"outcome_source!=transition":   {a, c},
		"category=positive,no_outcome": {a, c},
	} {
		f, err := s.j.For(everything).Feed(ctx, journal.FeedRequest{Filter: filter(t, "period=24h&"+q), Limit: 50})
		if err != nil {
			t.Fatal(q, err)
		}
		if len(f.Runs) != len(want) {
			t.Errorf("%s: %v, want %v", q, ids(f), want)
		}
	}
	facets, err := s.j.For(everything).Facets(ctx, journal.FacetsRequest{Filter: filter(t, "period=24h"), Fields: []string{"polarity", "outcome", "outcome_source"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := facets.Fields["outcome"].Values; len(v) != 2 {
		t.Fatalf("outcome values %+v", v)
	}
	if v := facets.Fields["polarity"].Values; len(v) != 2 || v[0].Count != 1 {
		t.Fatalf("polarity values %+v", v)
	}
}
