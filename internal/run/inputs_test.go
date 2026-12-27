package run_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/webhook"
)

func (h draftHook) try(t *testing.T) ([]run.Trial, string) {
	t.Helper()
	ctx := tenant.Background()
	var ids []uuid.UUID
	var held string
	if err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) (err error) {
		ids, held, err = h.eng.TryInputs(ctx, tx, uuid.MustParse(h.obj.ID), run.OriginPrepare, "p1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out := []run.Trial{}
	for _, id := range ids {
		out = append(out, trialEnd(t, h.eng, id))
	}
	return out, held
}

func (h draftHook) sendAbout(t *testing.T, key, body string) {
	t.Helper()
	ctx, w, err := h.eng.FindWebhook(tenant.Background(), h.hook)
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set("X-Charter-Object-Key", key)
	if _, err := h.eng.TakeEvent(ctx, w, header, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func about(trials []run.Trial) (out []string) {
	for _, tr := range trials {
		var in struct {
			Ticket struct{ Subject string } `json:"ticket"`
		}
		_ = json.Unmarshal(tr.Input, &in)
		s := in.Ticket.Subject
		if tr.State != run.TrialDone {
			s += ":" + tr.Reason
		}
		out = append(out, s)
	}
	return out
}

func ticket(subject string) string {
	return fmt.Sprintf(`{"ticket":{"id":"T-1","subject":%q,"body":"b"}}`, subject)
}

// What is tried: what a person gave before the events, the latest event of each thing, five at most, the same
// input once whatever its form; what is tried on the same files already is not tried again.
func TestTryInputs(t *testing.T) {
	h, ctx := newDraftHook(t, nil), tenant.Background()
	h.sendAbout(t, "OPS-1", ticket("one, first"))
	h.sendAbout(t, "OPS-1", ticket("one, then"))
	h.sendAbout(t, "OPS-2", ticket("two"))
	h.sendAbout(t, "", ticket("no key"))
	h.sendAbout(t, "", `{ "ticket": {"body":"b", "subject":"no key", "id":"T-1"} }`)
	h.sendAbout(t, "OPS-9", `{"other":1}`)
	waitFor(t, "the trials of the events", func() bool {
		return count(t, h.pool, `SELECT count(*) FROM trials WHERE state = 'done' AND origin = $1`, run.OriginEvent) == 5
	})
	calls := h.model.CallCount()
	got, held := h.try(t)
	if want := []string{"no key", "two", "one, then"}; !slices.Equal(about(got), want) || held != "" {
		t.Fatalf("%v %q, want %v", about(got), held, want)
	}
	if n := h.model.CallCount(); n != calls {
		t.Fatalf("%d calls for what was tried on the same files", n-calls)
	}
	asked := startTrial(t, h.eng, h.pool, run.TrialRequest{Object: uuid.MustParse(h.obj.ID), Connection: "support", Scenario: "classify", By: people["alice"],
		Input: json.RawMessage(ticket("by hand"))})
	trialEnd(t, h.eng, asked)
	for i := range 5 {
		h.sendAbout(t, fmt.Sprintf("NEW-%d", i), ticket(fmt.Sprintf("new %d", i)))
	}
	waitFor(t, "the trials of the new events", func() bool {
		return count(t, h.pool, `SELECT count(*) FROM trials WHERE state = 'done' AND origin = $1`, run.OriginEvent) == 10
	})
	// other files: every input is tried anew, now of the preparation
	h.files(t, func(p, c string) string {
		if p == "persona.md" {
			return c + "\nBe brief."
		}
		return c
	})
	got, _ = h.try(t)
	if want := []string{"by hand", "new 4", "new 3", "new 2", "new 1"}; !slices.Equal(about(got), want) {
		t.Fatalf("%v, want %v", about(got), want)
	}
	for _, tr := range got {
		if tr.Origin != run.OriginPrepare || tr.By == nil || *tr.By != people["alice"] || (tr.EventID == nil) != strings.Contains(string(tr.Input), "by hand") {
			t.Errorf("%+v", tr)
		}
		if _, err := h.eng.TrialOf(ctx, tr.ID, people["bob"]); err == nil {
			t.Error("another person reads the answer")
		}
	}
}

// A source whose events the package cannot read tells so with the latest of them; nothing is asked of the model.
func TestTryInputsUnread(t *testing.T) {
	h := newDraftHook(t, nil)
	h.sendAbout(t, "OPS-1", `{"other":1}`)
	h.sendAbout(t, "OPS-2", `{"other":2}`)
	got, _ := h.try(t)
	if len(got) != 1 || got[0].State != run.TrialFailed || got[0].Reason != run.TrialUnread || got[0].Detail == "" || !strings.Contains(string(got[0].Input), "2") || h.model.CallCount() != 0 {
		t.Fatalf("%+v, %d calls", got, h.model.CallCount())
	}
	h.files(t, func(p, c string) string {
		if strings.HasSuffix(p, "output.schema.json") {
			return "{"
		}
		return c
	})
	if got, held := h.try(t); len(got) != 0 || held != run.HeldPackage {
		t.Fatalf("a draft that makes no package: %v %q", got, held)
	}
}

// mapped makes the example agent take the events of the kind ticket alone.
func mapped(p, c string) string {
	if strings.HasPrefix(p, "connections/") {
		return strings.Replace(c, "tickets: {receiver: raw}", "tickets: {receiver: raw, event: {when: [{all: [{path: $.kind, in: [ticket]}]}], input: {ticket: {path: $.ticket}}, object_key: [{path: $.key}]}}", 1)
	}
	return c
}

// keep puts events the webhook has got into the base, the first the oldest.
func (h draftHook) keep(t *testing.T, bodies ...string) {
	t.Helper()
	for i, b := range bodies {
		exec(t, h.pool, `INSERT INTO webhook_events (id, org_id, webhook_id, at, outcome, headers, body) VALUES (gen_random_uuid(), charter_org(), $1, now() - make_interval(secs => $2), 'accepted', '{}', $3)`,
			h.hook, len(bodies)-i, []byte(b))
	}
}

// What the agent leaves out hides neither the events it is for, however many there are, nor that it cannot read them.
func TestTryInputsPastTheNoise(t *testing.T) {
	noise := slices.Repeat([]string{`{"kind":"comment"}`}, 70)
	h := newDraftHook(t, mapped)
	h.keep(t, append([]string{`{"kind":"ticket","key":"OPS-1"}`}, noise...)...)
	got, _ := h.try(t)
	if len(got) != 1 || got[0].Reason != run.TrialUnread {
		t.Fatalf("%+v", got)
	}
	h = newDraftHook(t, mapped)
	h.keep(t, append([]string{`{"kind":"ticket","key":"OPS-1",` + ticket("wanted")[1:]}, noise...)...)
	if got, _ := h.try(t); !slices.Equal(about(got), []string{"wanted"}) {
		t.Fatalf("%v", about(got))
	}
}

// Of many inputs people gave the latest are tried, and the events keep their place beside them.
func TestTryInputsGiven(t *testing.T) {
	h := newDraftHook(t, nil)
	give := func(n int) {
		for i := range n {
			exec(t, h.pool, `UPDATE trials SET input_at = input_at - interval '1 minute' WHERE object_id = $1`, h.obj.ID)
			startTrial(t, h.eng, h.pool, run.TrialRequest{Object: uuid.MustParse(h.obj.ID), Connection: "support", Scenario: "classify", By: people["alice"],
				Input: json.RawMessage(ticket(fmt.Sprintf("given %d", i)))})
		}
	}
	give(7)
	if got, _ := h.try(t); !slices.Equal(about(got), []string{"given 6", "given 5", "given 4", "given 3", "given 2"}) {
		t.Fatalf("%v", about(got))
	}
	h.keep(t, ticket("sent 0"), ticket("sent 1"), ticket("sent 2"))
	if got, _ := h.try(t); !slices.Equal(about(got), []string{"given 6", "given 5", "given 4", "sent 2", "sent 1"}) {
		t.Fatalf("%v", about(got))
	}
}

// A limit reached on the way keeps the trials started before it and says so without its numbers.
func TestTryInputsLimit(t *testing.T) {
	res := entitlementtest.NewResolver()
	h := newDraftHook(t, nil, func(c *run.Config) { c.Points = entitlement.NewPoints(res, nil) })
	h.keep(t, ticket("sent 0"), ticket("sent 1"), ticket("sent 2"))
	res.Limit("runs.start", limitOf(2, entitlement.PerOrg, entitlement.Day))
	if got, held := h.try(t); !slices.Equal(about(got), []string{"sent 2", "sent 1"}) || held != run.HeldLimit {
		t.Fatalf("%v %q", about(got), held)
	}
}

// The answers a draft got with the accesses of its creator do not go to the next one with the agent.
func TestTrialsStayWithTheCreator(t *testing.T) {
	ctx := tenant.Background()
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	eng := startPublisher(t, pool)
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	id, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	startTrial(t, eng, pool, run.TrialRequest{Object: uuid.MustParse(id), Connection: "support", Scenario: "classify", By: people["alice"], Input: json.RawMessage(ticket("one"))})
	if _, _, err := eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice")); err != nil {
		t.Fatal(err)
	}
	if l, err := eng.DraftTrials(ctx, uuid.MustParse(id)); err != nil || len(l) != 1 {
		t.Fatalf("the creator lost them: %+v %v", l, err)
	}
	if err := (&registry.Store{Pool: pool}).Transfer(ctx, "ticket-triage", people["bob"], audit.Actor{Name: "ops", Token: "ops"}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM trials WHERE object_id = $1`, id); n != 0 {
		t.Fatalf("%d trials went to the new owner", n)
	}
}

// acting makes the example agent change another system by itself.
func acting(brief string) func(p, c string) string {
	return func(p, c string) string {
		switch {
		case strings.HasSuffix(p, "scenario.yml"):
			return strings.Replace(c, "autonomy: advise", "autonomy: act\n  actions: [{id: act, title: Do it, function: tracker.assign, confirm: none}]", 1)
		case p == "agent.yml":
			c = strings.Replace(c, "tools: []", "tools:\n    - {ref: tracker, functions: [assign]}", 1)
			return strings.Replace(c, "  memory: none\n", "  memory: none\n  identities:\n    - {system: chat, account: triage-bot}\n", 1)
		case p == "persona.md":
			return c + brief
		}
		return c
	}
}

// The trials of a preparation are told to nobody: the channel hears of the events alone, and an agent that acts
// by itself only says what it would do. Clearing the webhook takes the inputs its events left in the trials.
func TestTryInputsStayQuiet(t *testing.T) {
	h, ctx := newDraftHook(t, acting("")), tenant.Background()
	exec(t, h.pool, `INSERT INTO connection_places (org_id, object_id, system, channel, confirmed_by, confirmed_at) VALUES (charter_org(), $1, 'chat', 'support-triage-shadow', $2, now())`,
		h.obj.ID, people["alice"])
	h.sendAbout(t, "OPS-1", ticket("one"))
	waitFor(t, "the event is told", func() bool { return h.ch.PostCount() == 1 })
	h.files(t, acting("\nBe brief."))
	got, _ := h.try(t)
	if len(got) != 1 || got[0].State != run.TrialDone || len(got[0].Result.Actions) == 0 || h.ch.PostCount() != 1 {
		t.Fatalf("%+v, %d messages", got, h.ch.PostCount())
	}
	if n := count(t, h.pool, `SELECT count(*) FROM drafts WHERE fingerprint <> $1`, ""); n != 0 {
		t.Fatalf("%d actions", n)
	}
	// one of a core that did not write yet which event a trial is of
	exec(t, h.pool, `UPDATE trials SET event_id = NULL WHERE object_id = $1 AND origin = 'event'`, h.obj.ID)
	if err := h.eng.ClearWebhook(ctx, webhook.Target{Object: uuid.MustParse(h.obj.ID), Connection: "support", Source: "tickets"}, as("alice")); err != nil {
		t.Fatal(err)
	}
	if n := count(t, h.pool, `SELECT count(*) FROM trials WHERE object_id = $1`, h.obj.ID); n != 0 {
		t.Fatalf("%d trials keep what was cleared", n)
	}
}

// A preparation that comes to be ready tries the draft on its inputs and does not wait for them; everybody who
// sees the draft sees how many there are. A limit takes the trials and not the preparation.
func TestPrepareTriesInputs(t *testing.T) {
	for name, limited := range map[string]bool{"tried": false, "a limit": true} {
		t.Run(name, func(t *testing.T) {
			pool, ctx := newDB(t), tenant.Background()
			p := publishPackage()
			p.Scenarios["check"] = run.Scenario{Name: "check", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "object",
				OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Template: `{{.output.reply}}`,
				Triggers: []run.Trigger{{Type: run.TriggerObject, Source: "review"}}, Object: &run.ScenarioObject{Label: "Check", Writes: []string{"notes"}}}
			p.Object.Actions = []run.ObjectAction{{Scenario: "check", Label: "Check", Writes: []string{"notes"}}}
			c := p.Connections["platform"]
			c.Scenarios = append(c.Scenarios, "check")
			p.Connections["platform"] = c
			p.Object.Transitions[0].Checks = `{{if not .ran.check}}not checked{{end}}`
			p.Object.Transitions[0].Prepare = &run.PrepareSpec{Label: "Prepare", Steps: []run.PrepareStep{{Scenario: "check", Label: "Checking"}}}
			applyPackage(t, pool, "1.0.0", p)
			answer := `{"category":"billing","queue":"billing","reason":"charged twice"}`
			h := draftHook{pool: pool, model: &stub.Model{Outputs: []string{answer, says("notes", "fine"), answer}}}
			h.eng, h.ch = startPublisherOn(t, pool, h.model)
			h.obj = draftWith(t, h.eng, "alice", exampleFiles(t, "ticket-triage", nil))
			h.hook = h.key(t, h.target())
			h.sendAbout(t, "OPS-1", ticket("one"))
			waitFor(t, "the trial of the event", func() bool {
				return count(t, pool, `SELECT count(*) FROM trials WHERE state = $1`, run.TrialDone) == 1
			})
			h.files(t, acting("\nBe brief."))
			if limited {
				exec(t, pool, `UPDATE objects SET created_account = NULL WHERE id = $1`, h.obj.ID) // nobody's accesses to read with
			}
			if _, started, err := h.eng.StartPrepare(ctx, h.obj.ID, "published", as("alice")); err != nil || !started {
				t.Fatalf("%v %v", started, err)
			}
			v := prepareEnd(t, func() run.ObjectView {
				v, err := h.eng.GetObject(ctx, h.obj.ID)
				if err != nil {
					t.Fatal(err)
				}
				return v
			})
			pr := v.Preparation
			if pr.State != run.PrepareReady {
				t.Fatalf("%+v", pr)
			}
			if limited {
				if len(pr.TrialIDs) != 0 || pr.Trials != nil || pr.TrialsHeld == "" {
					t.Fatalf("%+v", pr)
				}
				return
			}
			if len(pr.TrialIDs) != 1 || pr.Trials == nil || pr.Trials.Total != 1 || pr.TrialsHeld != "" {
				t.Fatalf("%+v", pr)
			}
			tr := trialEnd(t, h.eng, pr.TrialIDs[0])
			if v, _ := h.eng.GetObject(ctx, h.obj.ID); tr.State != run.TrialDone || tr.Origin != run.OriginPrepare || v.Preparation.Trials.Done != 1 {
				t.Fatalf("%+v %+v", tr, v.Preparation.Trials)
			}
		})
	}
}

// An event that came by /v1/hooks is kept in the run it started: the changes of a published agent are tried on it,
// for the owner of the agent. What a webhook got, what is too old and what a scenario keeps no bodies of is not
// taken from the runs; the trial goes with the run.
func TestTryInputsOfRuns(t *testing.T) {
	ctx := tenant.Background()
	answer := `{"category":"billing","queue":"billing","reason":"charged twice"}`
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	model := &stub.Model{Outputs: slices.Repeat([]string{answer}, 40)}
	h := draftHook{pool: pool, model: model}
	h.eng, h.ch = startPublisherOn(t, pool, model)
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	came := func(key, body string, change func(*run.Envelope)) string {
		t.Helper()
		env := run.Envelope{DeliveryID: uuid.NewString(), Trigger: run.Trigger{Type: "event", Source: "tickets"}, Connection: "support",
			Object: run.Object{Key: key}, Initiator: run.Initiator{Kind: "system", ID: "hook"}, Payload: json.RawMessage(body)}
		if change != nil {
			change(&env)
		}
		id, _, err := h.eng.Accept(ctx, "ticket-triage", "classify", env)
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, id)
		return id
	}
	came("OPS-1", ticket("one, first"), nil)
	one := came("OPS-1", ticket("one, then"), nil)
	two := came("OPS-2", ticket("two"), nil)
	came("OPS-3", ticket("of a webhook"), func(e *run.Envelope) { e.Webhook = uuid.NewString() })
	old := came("OPS-4", ticket("too old"), nil)
	exec(t, pool, `UPDATE runs SET received_at = now() - interval '15 days' WHERE id = $1`, old)
	id, _, err := h.eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	h.obj.ID = id
	told := h.ch.PostCount()
	got, held := h.try(t)
	if want := []string{"two", "one, then"}; !slices.Equal(about(got), want) || held != "" {
		t.Fatalf("%v %q, want %v", about(got), held, want)
	}
	if n := h.ch.PostCount(); n != told {
		t.Fatalf("%d messages of the trials", n-told)
	}
	list, err := h.eng.DraftTrials(ctx, uuid.MustParse(id))
	if err != nil || len(list) != 2 || list[0].Key != "OPS-2" || list[1].Key != "OPS-1" {
		t.Fatalf("%+v %v", list, err)
	}
	// the run is deleted by its age, its trial with it
	exec(t, pool, `UPDATE runs SET finished_at = now() - interval '91 days' WHERE id = $1`, two)
	if _, _, err := retainer(t, pool, 90, false, time.Minute).Retain(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(t, pool, two) || !exists(t, pool, one) || count(t, pool, `SELECT count(*) FROM trials WHERE run_id = $1`, two) != 0 ||
		count(t, pool, `SELECT count(*) FROM trials WHERE run_id = $1`, one) != 1 {
		t.Fatal("the trial of a deleted run stays, or another one went")
	}
	// a version that keeps no bodies: its runs are no inputs
	exec(t, pool, `UPDATE agent_versions SET package = jsonb_set(package, '{scenarios,classify,no_journal_bodies}', 'true') WHERE agent = $1`, "ticket-triage")
	if got, _ := h.try(t); len(got) != 0 {
		t.Fatalf("%v of a scenario without bodies", about(got))
	}
	exec(t, pool, `UPDATE agent_versions SET package = package #- '{scenarios,classify,no_journal_bodies}' WHERE agent = $1`, "ticket-triage")
	// who made the draft and does not own the agent any more
	exec(t, pool, `UPDATE agents SET owner_id = $2 WHERE name = $1`, "ticket-triage", people["bob"])
	if got, _ := h.try(t); len(got) != 0 {
		t.Fatalf("%v for one who is not the owner", about(got))
	}
}

// The event of a format of a driver is read by the driver: the run has the input itself.
func TestTryInputsOfAFormat(t *testing.T) {
	ctx, pool := tenant.Background(), newDB(t)
	applyPackage(t, pool, "1.0.0", writerPackage())
	h := draftHook{pool: pool, model: &stub.Model{Outputs: slices.Repeat([]string{`{"category":"billing","queue":"billing","reason":"r"}`}, 9)}}
	h.eng, h.ch = startPublisherOn(t, pool, h.model)
	upload(t, pool, "alice", "", triage(t, "1.0.0", func(p, c string) string {
		return strings.Replace(c, "tickets: {receiver: raw}", "tickets: {receiver: alertmanager}", 1)
	}))
	id, _, err := h.eng.Accept(ctx, "ticket-triage", "classify", run.Envelope{DeliveryID: "d", Trigger: run.Trigger{Type: "event", Source: "tickets"}, Connection: "support",
		Initiator: run.Initiator{Kind: "system", ID: "hook"}, Payload: json.RawMessage(ticket("read"))})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	if h.obj.ID, _, err = h.eng.OpenAgentDraft(ctx, "ticket-triage", "alert-triage", "platform", as("alice")); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.try(t); !slices.Equal(about(got), []string{"read"}) {
		t.Fatalf("%v", about(got))
	}
}
