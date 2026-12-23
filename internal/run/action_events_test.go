package run_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// startSubscribed starts an engine of the open build with one subscriber of action events.
func startSubscribed(t *testing.T, model *stub.Model) (*run.Engine, *pgxpool.Pool, *entitlementtest.Subscriber, *entitlement.Points) {
	t.Helper()
	pool := newDB(t)
	applyAgent(t, pool, advise)
	sub := entitlementtest.NewSubscriber("test")
	pts := entitlement.NewPoints(entitlement.OSS{}, nil).WithSubscribers([]entitlement.Subscriber{sub})
	drv, _, _, _ := stub.Set(model)
	cfg := testConfig()
	cfg.Points = pts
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
	return eng, pool, sub, pts
}

func byAction(evs []entitlement.Event) map[string][]entitlement.Event {
	out := map[string][]entitlement.Event{}
	for _, e := range evs {
		out[e.Action] = append(out[e.Action], e)
	}
	return out
}

// SC-004 of spec 021: a run with three calls of the model gives its start, every call with its tokens
// and cost, and its end; the calls sum to what the journal says of the run.
func TestRunEventsSumToTheJournal(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, sub, _ := startSubscribed(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: [][]driver.StepEvent{sc004Events()}})
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("e1", "o1"))
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	// xmin is of the whole cluster: an open transaction of another test holds the delivery a while
	waitFor(t, "the end of the run delivered", func() bool {
		_ = eng.DispatchNow(ctx)
		return len(byAction(sub.Events())["runs.finish"]) == 1
	})
	evs := byAction(sub.Events())
	if len(evs["runs.start"]) != 1 || len(evs["runs.finish"]) != 1 || len(evs["models.call"]) != 3 {
		t.Fatalf("events: start %d, finish %d, model calls %d", len(evs["runs.start"]), len(evs["runs.finish"]), len(evs["models.call"]))
	}
	var in, out, cost float64
	for _, e := range append(evs["models.call"], evs["usage.reconciled"]...) {
		in, out, cost = in+e.Quantities["tokens_in"], out+e.Quantities["tokens_out"], cost+e.Quantities["cost"]
	}
	var jin, jout float64
	var jcost float64
	if err := pool.QueryRow(ctx, `SELECT tokens_in, tokens_out, cost FROM runs WHERE id = $1`, id).Scan(&jin, &jout, &jcost); err != nil {
		t.Fatal(err)
	}
	if in != jin || out != jout || cost-jcost > 1e-9 || jcost-cost > 1e-9 {
		t.Fatalf("events %v/%v/%v, journal %v/%v/%v", in, out, cost, jin, jout, jcost)
	}
	if f := evs["runs.finish"][0]; f.Attrs["status"] != run.StatusOK || f.Org != access.DefaultOrg || f.Agent != "alert-triage" {
		t.Fatalf("the end: %+v", f)
	}
}

// A subscriber that fails keeps its place and gets everything once it is back; a slow one does not
// hold an action back: actions only write the outbox.
func TestSubscriberFailsAndIsSlow(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, sub, _ := startSubscribed(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	sub.FailNext(3)
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("f1", "o1"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	waitFor(t, "three failed deliveries", func() bool {
		_ = eng.DispatchNow(ctx)
		return sub.Tries() >= 3
	})
	waitFor(t, "the run delivered after the failures", func() bool {
		_ = eng.DispatchNow(ctx)
		return len(byAction(sub.Events())["runs.finish"]) == 1
	})
	if n := len(byAction(sub.Events())["runs.start"]); n != 1 {
		t.Fatalf("after the failures: %d starts", n)
	}
	lags, err := eng.SubscriberLags(ctx)
	if err != nil || len(lags) != 1 || lags[0].Events != 0 || lags[0].LastError != "" {
		t.Fatalf("lags %+v %v", lags, err)
	}
	sub.Delay(2 * time.Second)
	go func() { _ = eng.DispatchNow(tenant.Background()) }()
	start := time.Now()
	if _, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("f2", "o2")); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("an action waited %s for a slow subscriber", took)
	}
}

// The cursor goes by transaction ids: an event of a transaction that commits later than one with a
// greater seq is not jumped over.
func TestCursorWaitsForASlowTransaction(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, sub, pts := startSubscribed(t, &stub.Model{})
	slow, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	if err := pts.Emit(ctx, slow, entitlement.Event{Key: "slow", Org: access.DefaultOrg, Action: "test"}); err != nil {
		t.Fatal(err)
	}
	fast, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pts.Emit(ctx, fast, entitlement.Event{Key: "fast", Org: access.DefaultOrg, Action: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := fast.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := eng.DispatchNow(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(sub.Events()); n != 0 {
		t.Fatalf("given %d events while an earlier transaction is open", n)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both events", func() bool {
		_ = eng.DispatchNow(ctx)
		return len(sub.Events()) == 2
	})
	got := sub.Events()
	if len(got) != 2 || got[0].Key != "slow" || got[1].Key != "fast" {
		t.Fatalf("events %+v", got)
	}
}

// An action rolled back leaves no event: a new agent refused by its limit.
func TestRolledBackActionHasNoEvent(t *testing.T) {
	ctx := tenant.Background()
	pool := newDB(t)
	sub := entitlementtest.NewSubscriber("test")
	res := entitlementtest.NewResolver()
	res.Limit("agents.create", limitOf(0, entitlement.PerOrg, ""))
	pts := entitlement.NewPoints(res, nil).WithSubscribers([]entitlement.Subscriber{sub})
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"triage": advise}})
	if _, err := registry.ApplySourceWith(ctx, pool, pts, registry.Agent{Name: "refused", Team: "t", OwnerID: people["alice"]}, "1.0.0", "s", "", pkg); denial(err) == nil {
		t.Fatalf("not refused: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM action_events`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d events of a refused action (%v)", n, err)
	}
}

// A replica that starts without the subscriber (a rolling start with an older list) drops nothing: the
// events the subscriber is owed stay, and its cursor shows as lag, marked as not configured here.
func TestStartWithoutSubscribersKeepsEvents(t *testing.T) {
	ctx := tenant.Background()
	eng, pool, sub, _ := startSubscribed(t, &stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	sub.FailNext(1 << 30) // it takes nothing, so the first replica keeps the events owed to it
	id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope("k1", "o1"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	var owed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM action_events`).Scan(&owed); err != nil || owed == 0 {
		t.Fatalf("events before the second replica: %d %v", owed, err)
	}

	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"noise"}`}})
	cfg := testConfig()
	cfg.Points = entitlement.NewPoints(entitlement.OSS{}, nil)
	other, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = other.StopAndCancel(c)
	})
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM action_events`).Scan(&left); err != nil || left < owed {
		t.Fatalf("a replica without subscribers dropped events: %d of %d %v", left, owed, err)
	}
	lags, err := other.SubscriberLags(ctx)
	if err != nil || len(lags) != 1 || lags[0].Name != "test" || lags[0].Configured || lags[0].Events == 0 {
		t.Fatalf("the cursor seen from a replica without it: %+v %v", lags, err)
	}
}
