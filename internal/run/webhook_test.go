package run_test

import (
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// An action of a run is noted for its object before the call, so an event it causes is known for one;
// a call from the loop of the model is noted too. An event of a webhook with no place to answer asks
// nobody in the default channel: the approval waits in the UI.
func TestActsAreNoted(t *testing.T) {
	pool := newDB(t)
	scn := act
	applyAgent(t, pool, scn)
	eng, _, ch, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"summary":"a"}`, `{"summary":"b"}`}})
	acts := func(key string) int {
		return count(t, pool, `SELECT count(*) FROM agent_acts WHERE agent = 'alert-triage' AND object_key = $1`, key)
	}
	env := envelope("d1", "disk-db01")
	env.Webhook = uuid.NewString()
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", scn.Name, env)
	if err != nil {
		t.Fatal(err)
	}
	var wait, fp string
	waitFor(t, "the wait", func() bool {
		return pool.QueryRow(tenant.Background(), `SELECT w.id, d.fingerprint FROM waits w JOIN drafts d ON d.id = w.draft_id WHERE w.run_id = $1 AND w.state = 'open'`, id).
			Scan(&wait, &fp) == nil
	})
	if n := len(ch.ApprovalRequests()); n != 0 {
		t.Errorf("%d approvals asked in the default channel", n)
	}
	if n := acts("disk-db01"); n != 0 {
		t.Errorf("%d acts before the action", n)
	}
	if err := eng.Resolve(tenant.Background(), wait, driver.Person{ID: "jane.doe", Login: "jane.doe"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, pool, id); s != run.StatusOK {
		t.Fatalf("status %s", s)
	}
	if n := acts("disk-db01"); n != 1 {
		t.Errorf("%d acts after the action, want 1", n)
	}
	if n := ch.PostCount(); n != 0 {
		t.Errorf("%d messages in the default channel", n)
	}

	other, _, err := eng.Accept(tenant.Background(), "alert-triage", scn.Name, envelope("d2", "disk-db02"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (tools.PGStarted{Pool: pool}).Start(tenant.Background(), tools.StartedCall{RunID: other, State: "modeling", Function: "tracker.assign"}); err != nil {
		t.Fatal(err)
	}
	if n := acts("disk-db02"); n != 1 {
		t.Errorf("%d acts of a call of the loop, want 1", n)
	}
}

// Events of webhooks go after two weeks also when the installation keeps its runs for ever.
func TestWebhookEventsExpire(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, advise)
	ctx := tenant.Background()
	hook := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO webhooks (id, agent, connection, source) VALUES ($1, 'alert-triage', 'sre', 'alerts')`, hook); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{0, 13, 15} {
		if _, err := pool.Exec(ctx, `INSERT INTO webhook_events (id, webhook_id, outcome, at) VALUES ($1, $2, 'filtered', now() - make_interval(days => $3))`,
			uuid.New(), hook, days); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO agent_acts (agent, object_key, at) VALUES ('alert-triage', $1, now() - make_interval(days => $2))`,
			strconv.Itoa(days), days); err != nil {
			t.Fatal(err)
		}
	}
	startEngine(t, pool, &stub.Model{}) // retention runs at start
	waitFor(t, "the old event to go", func() bool { return count(t, pool, `SELECT count(*) FROM webhook_events WHERE $1 = ''`, "") == 2 })
	waitFor(t, "the old acts to go", func() bool { return count(t, pool, `SELECT count(*) FROM agent_acts WHERE $1 = ''`, "") == 1 })
}
