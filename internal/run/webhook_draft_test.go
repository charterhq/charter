package run_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

const refund = `{"ticket":{"id":"T-1","subject":"Refund","body":"charged twice"}}`

type draftHook struct {
	ch    *stub.Channel
	eng   *run.Engine
	pool  *pgxpool.Pool
	model *stub.Model
	obj   run.ObjectView
	hook  uuid.UUID
}

// newDraftHook is a draft of alice with a key for its source tickets.
func newDraftHook(t *testing.T, fix func(path, content string) string, more ...func(*run.Config)) draftHook {
	t.Helper()
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", publishPackage())
	outputs := make([]string, 40)
	for i := range outputs {
		outputs[i] = `{"category":"billing","queue":"billing","reason":"charged twice"}`
	}
	h := draftHook{pool: pool, model: &stub.Model{Outputs: outputs}}
	h.eng, h.ch = startPublisherOn(t, pool, h.model, more...)
	h.obj = draftWith(t, h.eng, "alice", exampleFiles(t, "ticket-triage", fix))
	h.hook = h.key(t, webhook.Target{Object: uuid.MustParse(h.obj.ID), Connection: "support", Source: "tickets"})
	return h
}

func (h draftHook) target() webhook.Target {
	return webhook.Target{Object: uuid.MustParse(h.obj.ID), Connection: "support", Source: "tickets"}
}

func (h draftHook) key(t *testing.T, to webhook.Target) uuid.UUID {
	t.Helper()
	if ok, err := h.eng.TakesEvents(tenant.Background(), to); err != nil || !ok {
		t.Fatalf("the draft takes no events of %s: %v", to, err)
	}
	id, err := (&webhook.Store{Pool: h.pool}).SetKey(tenant.Background(), to, webhook.ModeHeader, "whk_test", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (h draftHook) send(t *testing.T, body, delivery string) run.EventResult {
	t.Helper()
	ctx, w, err := h.eng.FindWebhook(tenant.Background(), h.hook)
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	if delivery != "" {
		header.Set("X-Charter-Delivery-Id", delivery)
	}
	res, err := h.eng.TakeEvent(ctx, w, header, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (h draftHook) publish(t *testing.T) {
	t.Helper()
	ctx := tenant.Background()
	obj, err := h.eng.GetObject(ctx, h.obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.eng.StartTransition(ctx, obj.ID, "published", obj.Rev, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	var w run.WaitView
	if err := json.Unmarshal(waitEvent(t, h.eng, obj.ID, "wait.opened").Data, &w); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
		t.Fatal(err)
	}
	if s := waitDone(t, h.pool, id); s != run.StatusOK {
		t.Fatalf("publish: %s %s", s, runError(t, h.pool, id))
	}
}

func (h draftHook) files(t *testing.T, fix func(path, content string) string) {
	t.Helper()
	b, _ := json.Marshal(exampleFiles(t, "ticket-triage", fix))
	exec(t, h.pool, `UPDATE objects SET attrs = jsonb_set(attrs, '{files}', $2::jsonb) WHERE id = $1`, h.obj.ID, string(b))
}

// The way of a draft: an event is tried before anything is published, the publication keeps the address and
// the key, and the next event makes a run.
func TestWebhookOfDraft(t *testing.T) {
	h, ctx := newDraftHook(t, nil), tenant.Background()
	first := h.send(t, refund, "d1")
	if first.Outcome != run.EventTrial {
		t.Fatalf("%+v", first)
	}
	if r := h.send(t, refund, "d1"); r.Outcome != run.EventDuplicate {
		t.Errorf("the same delivery: %+v", r)
	}
	if r := h.send(t, `{"other":1}`, "d2"); r.Outcome != run.EventRejected || r.Reason != run.ReasonInputSchema {
		t.Errorf("an event that does not fit: %+v", r)
	}
	evs, err := h.eng.WebhookEvents(ctx, h.target(), uuid.Nil, 10)
	if err != nil || len(evs) != 3 || len(evs[2].Trials) != 1 {
		t.Fatalf("%+v %v", evs, err)
	}
	tr := trialEnd(t, h.eng, evs[2].Trials[0])
	if tr.State != run.TrialDone || !strings.Contains(tr.Answer, "charged twice") {
		t.Fatalf("%+v %+v", tr, tr.Result)
	}
	// the answer shows what the accesses of the creator read: it is told to nobody else
	if _, err := h.eng.TrialOf(ctx, tr.ID, people["alice"]); err != nil {
		t.Errorf("the creator: %v", err)
	}
	if _, err := h.eng.TrialOf(ctx, tr.ID, people["bob"]); !errors.Is(err, run.ErrNoTrial) {
		t.Errorf("another person: %v", err)
	}
	if n := count(t, h.pool, `SELECT count(*) FROM runs WHERE agent = $1`, "ticket-triage"); n != 0 {
		t.Fatalf("%d runs of an agent that is not published", n)
	}

	h.publish(t)
	if r := h.send(t, refund, "d3"); r.Outcome != run.EventAccepted {
		t.Fatalf("after the publication, at the same address: %+v", r)
	}
	waitFor(t, "the run", func() bool {
		return count(t, h.pool, `SELECT count(*) FROM runs WHERE agent = $1 AND state = 'done'`, "ticket-triage") == 1
	})
	list, err := h.eng.Webhooks(ctx, webhook.Target{Agent: "ticket-triage"})
	if err != nil || len(list) != 1 || list[0].ID == nil || *list[0].ID != h.hook || list[0].Key == nil {
		t.Errorf("the webhooks of the agent: %+v %v", list, err)
	}
	if evs, err := h.eng.WebhookEvents(ctx, webhook.Target{Agent: "ticket-triage", Connection: "support", Source: "tickets"}, uuid.Nil, 10); err != nil || len(evs) != 4 {
		t.Errorf("%d events went with it: %v", len(evs), err)
	}
}

// While the draft makes no package an event is a sample for the one who writes it: kept with its body, not
// tried, not refused; mended, the event is run again.
func TestWebhookSample(t *testing.T) {
	h, ctx := newDraftHook(t, nil), tenant.Background()
	h.files(t, func(p, c string) string {
		if strings.HasSuffix(p, "output.schema.json") {
			return "{"
		}
		return c
	})
	r := h.send(t, refund, "")
	if r.Outcome != run.EventSample || h.model.CallCount() != 0 {
		t.Fatalf("%+v, %d calls of the model", r, h.model.CallCount())
	}
	list, err := h.eng.Webhooks(ctx, webhook.Target{Object: uuid.MustParse(h.obj.ID)})
	if err != nil || len(list) != 1 || list[0].State == run.WebhookUnused || list[0].Key == nil {
		t.Errorf("the webhook of a draft that does not load: %+v %v", list, err)
	}
	if _, _, body, err := h.eng.WebhookEventBody(ctx, h.target(), r.ID, as("alice")); err != nil || !strings.Contains(string(body), "charged twice") {
		t.Errorf("the sample %q: %v", body, err)
	}
	h.files(t, nil)
	if again, err := h.eng.ReplayEvent(ctx, h.target(), r.ID, "again", as("alice")); err != nil || again.Outcome != run.EventTrial {
		t.Errorf("run again: %+v %v", again, err)
	}
}

// A webhook of a draft spends the model of its owner only so many times a day.
func TestWebhookTrialsOfADay(t *testing.T) {
	h := newDraftHook(t, nil)
	for i := range 20 {
		if r := h.send(t, refund, ""); r.Outcome != run.EventTrial {
			t.Fatalf("event %d: %+v", i, r)
		}
	}
	if r := h.send(t, refund, ""); r.Outcome != run.EventHeld || r.Reason != run.ReasonLimit {
		t.Fatalf("over the number: %+v", r)
	}
	// by hand it goes past the number, and does not take from it
	var held uuid.UUID
	if err := h.pool.QueryRow(tenant.Background(), `SELECT id FROM webhook_events WHERE outcome = 'held'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if again, err := h.eng.ReplayEvent(tenant.Background(), h.target(), held, "again", as("alice")); err != nil || again.Outcome != run.EventTrial {
		t.Errorf("by hand: %+v %v", again, err)
	}
	exec(t, h.pool, `UPDATE webhook_events SET at = at - interval '25 hours' WHERE webhook_id = $1`, h.hook)
	if r := h.send(t, refund, ""); r.Outcome != run.EventTrial {
		t.Errorf("the next day: %+v", r)
	}
}

// A model renames the source after the key was given to a system: the address still leads to the agent.
func TestWebhookRenamedSource(t *testing.T) {
	h, ctx := newDraftHook(t, nil), tenant.Background()
	h.files(t, func(p, c string) string {
		c = strings.Replace(c, "source: tickets}", "source: requests}", 1)
		return strings.Replace(c, "    tickets: {receiver", "    requests: {receiver", 1)
	})
	h.publish(t)
	list, err := h.eng.Webhooks(ctx, webhook.Target{Agent: "ticket-triage"})
	if err != nil || len(list) != 1 || list[0].Source != "requests" || list[0].ID == nil || *list[0].ID != h.hook {
		t.Fatalf("%+v %v", list, err)
	}
	if r := h.send(t, refund, "d1"); r.Outcome != run.EventAccepted {
		t.Errorf("%+v", r)
	}
}

// A draft put away takes nothing any more, and its address says nothing.
func TestWebhookOfArchivedDraft(t *testing.T) {
	h, ctx, yes := newDraftHook(t, nil), tenant.Background(), true
	if _, err := h.eng.UpdateObjectAs(ctx, h.obj.ID, run.ObjectUpdate{Archived: &yes}, as("alice")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.eng.FindWebhook(ctx, h.hook); !errors.Is(err, run.ErrAgentNotFound) {
		t.Errorf("still taken: %v", err)
	}
}

// The end of a trial is told in the channel the creator proved, as the common bot, with what the agent would
// call; nowhere before that. The right goes to the agent with the publication.
func TestTrialIsTold(t *testing.T) {
	h, ctx := newDraftHook(t, func(p, c string) string {
		switch {
		case strings.HasSuffix(p, "scenario.yml"):
			return strings.Replace(c, "autonomy: advise", "autonomy: act\n  actions: [{id: act, title: Do it, function: tracker.assign, confirm: none}]", 1)
		case p == "agent.yml":
			c = strings.Replace(c, "tools: []", "tools:\n    - {ref: tracker, functions: [assign]}", 1)
			return strings.Replace(c, "  memory: none\n", "  memory: none\n  identities:\n    - {system: chat, account: triage-bot}\n", 1)
		}
		return c
	}), tenant.Background()
	ended := func(delivery string) {
		t.Helper()
		h.send(t, refund, delivery)
		evs, err := h.eng.WebhookEvents(ctx, h.target(), uuid.Nil, 1)
		if err != nil || len(evs[0].Trials) != 1 {
			t.Fatalf("%+v %v", evs, err)
		}
		if tr := trialEnd(t, h.eng, evs[0].Trials[0]); tr.State != run.TrialDone || len(tr.Result.Actions) != 1 {
			t.Fatalf("%+v %+v", tr, tr.Result)
		}
	}
	ended("d1")
	holder, channel := run.Holder{Object: uuid.MustParse(h.obj.ID)}, "support-triage-shadow"
	if err := h.eng.SendPlaceCode(ctx, holder, channel); err != nil {
		t.Fatal(err)
	}
	if h.ch.PostCount() != 1 {
		t.Fatalf("%d messages before the channel is proved", h.ch.PostCount()-1)
	}
	m, _ := h.ch.LastPost()
	if err := h.eng.ConfirmPlace(ctx, holder, channel, regexp.MustCompile(`\b\d{6}\b`).FindString(m.Text), as("alice")); err != nil {
		t.Fatal(err)
	}
	ended("d2")
	waitFor(t, "the message", func() bool { return h.ch.PostCount() == 2 })
	m, _ = h.ch.LastPost()
	if m.Target.Channel != channel || len(m.Identities) != 0 || !strings.Contains(m.Text, "nothing was changed") || !strings.Contains(m.Text, "charged twice") ||
		!strings.Contains(m.Text, "Would call tracker.assign") {
		t.Errorf("%+v", m)
	}
	h.publish(t)
	if ok, err := run.PlaceConfirmed(ctx, h.pool, "ticket-triage", channel); err != nil || !ok {
		t.Errorf("the agent has to prove the channel again: %v", err)
	}
}
