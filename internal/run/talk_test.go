package run_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

func talker(name string) run.Person { return run.Person{Actor: as(name)} }

func talkAgent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios: map[string]run.Scenario{"chat": {Name: "chat", Level: 2, ModelClass: "c", Autonomy: "advise", Memory: "thread",
			OutputSchema: json.RawMessage(`{"type":"object","required":["reply"]}`), Triggers: []run.Trigger{{Type: "message", Source: "people"}}}},
		Connections: map[string]run.Connection{"team": {Name: "team", Status: run.ConnActive, Scenarios: []string{"chat"},
			Triggers: map[string]run.ConnectionTrigger{"people": {Receiver: run.ReceiverWeb}}}},
	})
}

// A person stops the answer of the talk: the model is cut, the answer is closed, the talk goes on.
func TestStopTalk(t *testing.T) {
	pool := newDB(t)
	talkAgent(t, pool)
	model := &stub.Model{Block: true, Outputs: []string{`{"reply":"never"}`, `{"reply":"again"}`}}
	eng, _, _, _ := startEngine(t, pool, model)
	ctx, alice := tenant.Background(), access.ForAccount(people["alice"])

	id, r, _, _, err := eng.StartTalk(ctx, alice, "alert-triage", talker("alice"), "m1", "a long question")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the model", func() bool { return model.CallCount() == 1 })
	if v, err := eng.Talk(ctx, people["alice"], id); err != nil || !v.Running || v.Title != "a long question" {
		t.Fatalf("the talk: %+v %v", v, err)
	}
	if n, err := eng.StopTalk(ctx, id, as("alice")); err != nil || n != 1 {
		t.Fatalf("stopped %d, %v", n, err)
	}
	if st := waitDone(t, pool, r); st != run.StatusCancelled {
		t.Fatalf("status %s", st)
	}
	if n, err := eng.StopTalk(ctx, id, as("alice")); err != nil || n != 0 {
		t.Fatalf("a stop of nothing: %d, %v", n, err)
	}
	ms, err := eng.TalkMessages(ctx, id, run.MessagePage{})
	if err != nil || len(ms) != 2 || ms[1].Status != "stopped" {
		t.Fatalf("messages %+v %v", ms, err)
	}
	r, _, _, err = eng.SayTalk(ctx, alice, id, talker("alice"), "m2", "a short one")
	if err != nil {
		t.Fatal(err)
	}
	if st := waitDone(t, pool, r); st != run.StatusOK {
		t.Fatalf("after the stop: %s", st)
	}
	var in run.MessageInput
	if err := json.Unmarshal(model.InputAt(1), &in); err != nil || len(in.History) != 1 || in.History[0].Text != "a long question" || in.Object != nil {
		t.Fatalf("the input of the next message: %+v %v", in, err)
	}
}

// What was said in a talk nobody speaks in is gone after its retention; the row stays, so its runs stay closed.
func TestTalkRetention(t *testing.T) {
	pool := newDB(t)
	talkAgent(t, pool)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"reply":"hello"}`}})
	ctx, alice := tenant.Background(), access.ForAccount(people["alice"])
	var ids []string
	for _, text := range []string{"old", "new"} {
		id, r, _, _, err := eng.StartTalk(ctx, alice, "alert-triage", talker("alice"), text, text)
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, r)
		ids = append(ids, id)
	}
	if _, err := pool.Exec(ctx, `UPDATE conversations SET updated_at = $2 WHERE id = $1`, ids[0], time.Now().Add(-run.TalkRetention-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CleanupObjects(ctx); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{0, 2} {
		ms, err := eng.TalkMessages(ctx, ids[i], run.MessagePage{})
		if err != nil || len(ms) != want {
			t.Errorf("talk %d: %d messages, want %d, %v", i, len(ms), want, err)
		}
		evs, _, err := eng.TalkEvents(ctx, ids[i], 0, 0)
		if err != nil || (len(evs) == 0) != (want == 0) {
			t.Errorf("talk %d: %d events, %v", i, len(evs), err)
		}
	}
	if v, err := eng.Talk(ctx, people["alice"], ids[0]); err != nil || v.ArchivedAt == nil || v.Title != "" {
		t.Errorf("the old talk: %+v %v", v, err)
	}
}

// A stop finds a run at any moment: between its steps, as a step opens, after its end.
func TestStopTalkAnyMoment(t *testing.T) {
	pool := newDB(t)
	talkAgent(t, pool)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{Outputs: []string{`{"reply":"hello"}`}})
	ctx, alice := tenant.Background(), access.ForAccount(people["alice"])
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			id, r, _, _, err := eng.StartTalk(ctx, alice, "alert-triage", talker("alice"), fmt.Sprint(i), "hello")
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(time.Duration(i) * 12 * time.Millisecond)
			if _, err := eng.StopTalk(ctx, id, as("alice")); err != nil && !errors.Is(err, run.ErrRunActing) {
				t.Errorf("stop %d: %v", i, err)
			}
			if st := waitDone(t, pool, r); st != run.StatusOK && st != run.StatusCancelled {
				t.Errorf("talk %d: %s", i, st)
			}
		})
	}
	wg.Wait()
}
