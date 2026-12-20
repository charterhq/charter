package run_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// answered opens a conversation about an object, says one message and waits for the answer; the
// model names a positive result. It gives the engine, the ids and the number of the answer.
func answered(t *testing.T) (*run.Engine, string, string, int64, string) {
	t.Helper()
	pool := newDB(t)
	p := builderPackage()
	scn := p.Scenarios["intake"]
	scn.Outcomes = triageOutcomes
	p.Scenarios["intake"] = scn
	applyPackage(t, pool, "1.0.0", p)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"reply":"Done","_charter_outcome":"ticket_created"}`}})
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "New agent", map[string]any{"team": "sre"}, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	runID, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "triage alerts", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, runID); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	if r := result(t, pool, runID); ptr(r.eff) != "positive" {
		t.Fatalf("before ratings: %s", ptr(r.eff))
	}
	msgs, err := eng.Messages(ctx, obj.ID, conv.ID, run.MessagePage{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Role == "agent" && m.RunID == runID {
			return eng, obj.ID, conv.ID, m.Seq, runID
		}
	}
	t.Fatal("no answer")
	return nil, "", "", 0, ""
}

// Story 3, scenarios 6 and 7, SC-007: a thumb down on a positive result makes the run negative; a
// repeated rating of the same person replaces the earlier one; taking a rating back brings the last
// current rating of another person, without one the polarity of the result. The reader sees their
// own rating on the answer.
func TestRatings(t *testing.T) {
	eng, obj, conv, seq, _ := answered(t)
	ctx := tenant.Background()
	rate := func(person, value, want string) {
		t.Helper()
		got, pol, err := eng.RateMessage(ctx, obj, conv, seq, person, value)
		if err != nil {
			t.Fatal(err)
		}
		if got != value || ptr(pol) != want {
			t.Fatalf("%s %q: rating %q polarity %s, want %s", person, value, got, ptr(pol), want)
		}
	}
	rate("alice", run.RatingDown, "negative") // scenario 6: the rating beats the result
	rate("alice", run.RatingUp, "positive")   // the same person again: replaces
	rate("bob", run.RatingDown, "negative")   // the last one of anybody
	rate("bob", "", "positive")               // SC-007: B takes it back – A's thumb up
	rate("alice", "", "positive")             // nobody rates: the polarity of the result

	msgs, err := eng.Messages(ctx, obj, conv, run.MessagePage{Person: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	rate("bob", run.RatingUp, "positive")
	again, _ := eng.Messages(ctx, obj, conv, run.MessagePage{Person: "bob"})
	for i, m := range msgs {
		if m.Seq == seq && (m.Rating != "" || again[i].Rating != run.RatingUp) {
			t.Fatalf("own rating %q then %q", m.Rating, again[i].Rating)
		}
	}
}

// Two people rate at once: the run is locked, the polarity follows the last row written.
func TestRatingsAtOnce(t *testing.T) {
	eng, obj, conv, seq, runID := answered(t)
	ctx := tenant.Background()
	var wg sync.WaitGroup
	for i, v := range []string{run.RatingUp, run.RatingDown, run.RatingUp, run.RatingDown} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := eng.RateMessage(ctx, obj, conv, seq, "p"+string(rune('a'+i)), v); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	pool := run.PoolForTest(eng)
	var last int16
	var eff string
	if err := pool.QueryRow(ctx, `SELECT value FROM run_ratings WHERE run_id = $1 ORDER BY id DESC LIMIT 1`, runID).Scan(&last); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, `SELECT eff_polarity FROM runs WHERE id = $1`, runID).Scan(&eff)
	if (last == 1) != (eff == "positive") {
		t.Fatalf("last rating %d, polarity %s", last, eff)
	}
}

// Only an agent's answer with its run is rated; a message that is not there is not found.
func TestRatingRefused(t *testing.T) {
	eng, obj, conv, seq, _ := answered(t)
	ctx := tenant.Background()
	if _, _, err := eng.RateMessage(ctx, obj, conv, seq-1, "alice", run.RatingUp); !errors.Is(err, run.ErrNotRated) {
		t.Fatalf("a person's message: %v", err)
	}
	if _, _, err := eng.RateMessage(ctx, obj, conv, seq+100, "alice", run.RatingUp); !errors.Is(err, run.ErrMessageNotFound) {
		t.Fatalf("no message: %v", err)
	}
	if _, _, err := eng.RateMessage(ctx, obj, "nope", seq, "alice", run.RatingUp); err == nil || !strings.Contains(err.Error(), "conversation") {
		t.Fatalf("no conversation: %v", err)
	}
}
