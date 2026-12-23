package run_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/drivers/stub"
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
	if got, held := h.try(t); len(got) != 0 || held == "" {
		t.Fatalf("a draft that makes no package: %v %q", got, held)
	}
}

// acting makes the example agent change another system by itself.
func acting(brief string) func(p, c string) string {
	return func(p, c string) string {
		switch {
		case strings.HasSuffix(p, "scenario.yml"):
			return strings.Replace(c, "autonomy: advise", "autonomy: act\n  action: tracker.assign", 1)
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
	if len(got) != 1 || got[0].State != run.TrialDone || !got[0].Result.Action || h.ch.PostCount() != 1 {
		t.Fatalf("%+v, %d messages", got, h.ch.PostCount())
	}
	if n := count(t, h.pool, `SELECT count(*) FROM drafts WHERE fingerprint <> $1`, ""); n != 0 {
		t.Fatalf("%d actions", n)
	}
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
