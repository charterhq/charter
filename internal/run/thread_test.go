package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// threaded answers with a main message and a part for each item.
func threaded() run.Scenario {
	scn := advise
	scn.Template = `Verdict: {{ .output.verdict }}{{ range .output.items }}{{ thread }}item {{ . }}{{ end }}`
	return scn
}

func items(n int) string {
	var l []string
	for i := 1; i <= n; i++ {
		l = append(l, fmt.Sprint(i))
	}
	return `{"verdict":"noise","items":[` + strings.Join(l, ",") + `]}`
}

// startThreaded starts an engine with a channel that repeats a failed step at once.
func startThreaded(t *testing.T, pool *pgxpool.Pool, outputs ...string) (*run.Engine, *stub.Channel) {
	t.Helper()
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: outputs})
	cfg := testConfig()
	cfg.RetryPolicy = nowRetry{}
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5e9)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	return eng, ch
}

func postTexts(ch *stub.Channel) []string {
	var out []string
	for _, p := range ch.Posts {
		out = append(out, p.Target.Thread+"|"+p.Text)
	}
	return out
}

func remembered(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM run_messages WHERE run_id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The main message goes first, the parts follow in its thread, in order; the journal has a delivery
// named after the channel and a message step for each post; the rows of the posts go with the record.
func TestThreadOrderAndRoot(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(2))
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	want := "|Verdict: noise post-1|item 1 post-1|item 2"
	if got := strings.Join(postTexts(ch), " "); got != want {
		t.Fatalf("posts %q, want %q", got, want)
	}
	if ch.Posts[0].Data == nil || ch.Posts[1].Data != nil {
		t.Fatal("the raw output goes with the main message only")
	}
	if got := kinds(subSteps(t, pool, id)); got != "model_call:ok delivery:ok:chat message:ok:main message:ok:thread-1 message:ok:thread-2" {
		t.Fatalf("steps %s", got)
	}
	if n := remembered(t, pool, id); n != 0 {
		t.Fatalf("%d rows of posts after the record", n)
	}
}

// A run launched from a thread answers in that thread, all of it.
func TestThreadOfTheLaunch(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(2))
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	waitDone(t, pool, id)
	if got := strings.Join(postTexts(ch), " "); got != "t1|Verdict: noise t1|item 1 t1|item 2" {
		t.Fatalf("posts %q", got)
	}
}

// Shadow: the main message in the root of the shadow channel, the parts in its thread.
func TestThreadInShadow(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios: map[string]run.Scenario{"triage": threaded()},
		Connections: map[string]run.Connection{
			"sre": {Name: "sre", Scenarios: []string{"triage"}, Status: run.ConnShadow, Channels: map[string]string{"shadow": "chan-shadow"}},
		},
	})
	eng, ch := startThreaded(t, pool, items(1))
	env := envelope("d1", "")
	env.Reply = &driver.Target{Channel: "alert-chan", Thread: "root"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	waitDone(t, pool, id)
	if len(ch.Posts) != 2 || ch.Posts[0].Target.Channel != "chan-shadow" || ch.Posts[0].Target.Thread != "" ||
		ch.Posts[1].Target.Channel != "chan-shadow" || ch.Posts[1].Target.Thread != "post-1" {
		t.Fatalf("posts %+v", ch.Posts)
	}
}

// A channel that breaks on the third post: the repeated step does not post the main message and the
// first part again, it goes on from the second part under the same main message.
func TestThreadRepeatPostsOnlyTheRest(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(3))
	ch.FailAt, ch.FailErr = 3, errors.New("chat is down for a moment")
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	want := "|Verdict: noise post-1|item 1 post-1|item 2 post-1|item 3"
	if got := strings.Join(postTexts(ch), " "); got != want {
		t.Fatalf("posts %q, want %q", got, want)
	}
	got := kinds(subSteps(t, pool, id))
	if !strings.Contains(got, "delivery:failed:chat") || !strings.Contains(got, "message:failed:thread-2") ||
		strings.Count(got, "message:ok:main") != 1 || strings.Count(got, "message:ok:thread-2") != 1 {
		t.Fatalf("steps %s", got)
	}
}

// A message the channel refuses is not posted again: the run fails with the answer of the channel.
func TestThreadRefusedIsNotRepeated(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(2))
	ch.FailAt, ch.FailErr = 2, fmt.Errorf("HTTP 400: message too long: %w", driver.ErrRejected)
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if e := runError(t, pool, id); !strings.Contains(e, "message too long") {
		t.Fatalf("error %q", e)
	}
	if n := ch.PostCount(); n < 1 || ch.Posts[0].Text != "Verdict: noise" {
		t.Fatalf("posts %q", postTexts(ch))
	}
	for _, p := range ch.Posts[1:] {
		if strings.HasPrefix(p.Text, "item 1") {
			t.Fatalf("the refused part was posted again: %q", postTexts(ch))
		}
	}
}

// Over 50 messages: the main one, 48 parts and one that counts the rest, with a warning.
func TestThreadCutAtFifty(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(60))
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	waitDone(t, pool, id)
	if n := ch.PostCount(); n != 50 {
		t.Fatalf("%d posts", n)
	}
	if last := ch.Posts[49]; last.Text != "… and 12 more – see the run journal" || last.Target.Thread != "post-1" {
		t.Fatalf("last post %+v", last)
	}
	if got := kinds(subSteps(t, pool, id)); !strings.HasSuffix(got, "message:ok:thread-48 message:ok:more") {
		t.Fatalf("steps %s", got[max(0, len(got)-120):])
	}
	var parts int
	if err := pool.QueryRow(tenant.Background(), `
		SELECT (data->>'parts')::int FROM journal_events WHERE run_id = $1 AND kind = 'run.warning' AND data->>'reason' = 'thread_truncated'`,
		id).Scan(&parts); err != nil || parts != 60 {
		t.Fatalf("warning: parts %d, %v", parts, err)
	}
}

// A template without {{thread}} gives one message, as before.
func TestNoThreadIsOneMessage(t *testing.T) {
	pool := newDB(t)
	scn := advise
	scn.Template = `Verdict: {{ .output.verdict }}`
	applyAgent(t, pool, scn)
	eng, ch := startThreaded(t, pool, items(2))
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", replied("d1", "fp1"))
	waitDone(t, pool, id)
	if got := strings.Join(postTexts(ch), " "); got != "t1|Verdict: noise" {
		t.Fatalf("posts %q", got)
	}
}

// A journal that stops taking writes in the middle of a delivery does not stop it: every message
// goes out once, and the lost steps are counted.
func TestThreadSurvivesABrokenJournal(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	log := &warnings{}
	drv, _, ch, _ := stub.Set(&stub.Model{Outputs: []string{items(3)}})
	cfg := testConfig()
	cfg.Logger = slog.New(log)
	eng, err := run.New(pool, drv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// the journal goes down once the main message is out
	run.SetStepWriteHook(eng, func(context.Context) error {
		if ch.PostCount() >= 1 {
			return errors.New("journal is down")
		}
		return nil
	})
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5e9)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	})
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %q", status)
	}
	if n := ch.PostCount(); n != 4 {
		t.Fatalf("%d posts: %q", n, postTexts(ch))
	}
	if events, count := dropped(t, pool, id); events == 0 || count == 0 {
		t.Fatalf("dropped steps: %d events, count %d", events, count)
	}
}

// A conversation keeps the answer as one message of the agent, its pieces joined: the next turn sees
// it whole, while the channel gets the main message and its thread.
func TestThreadIsOneMessageOfTheConversation(t *testing.T) {
	pool := newDB(t)
	scn := talk
	scn.Template = `{{ .output.reply }}{{ thread }}details`
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	model := &stub.Model{Outputs: []string{`{"reply":"first answer"}`, `{"reply":"second answer"}`}}
	eng, _, ch, _ := startEngine(t, pool, model)
	ctx := tenant.Background()
	for i, text := range []string{"hello", "and then?"} {
		id, _, err := eng.Accept(ctx, "alert-triage", "talk", message("thread-1", fmt.Sprintf("m%d", i), "alice", text))
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, pool, id)
	}
	var second run.MessageInput
	if err := json.Unmarshal(model.InputAt(1), &second); err != nil {
		t.Fatal(err)
	}
	if h := second.History; len(h) != 2 || h[1].Text != "first answer\n\ndetails" {
		t.Fatalf("history %+v", h)
	}
	if n := ch.PostCount(); n != 4 {
		t.Fatalf("%d posts", n)
	}
}

// A channel that times out is a slow channel, not a model timeout: the delivery is repeated as any
// other step, not failed after the second try.
func TestDeliveryTimeoutIsNoModelTimeout(t *testing.T) {
	pool := newDB(t)
	applyAgent(t, pool, threaded())
	eng, ch := startThreaded(t, pool, items(1))
	ch.PostErr = fmt.Errorf("post: %w", driver.ErrTimeout)
	env := envelope("d1", "fp1")
	env.Reply = &driver.Target{System: "chat", Channel: "ops"}
	id, _, _ := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %q", status)
	}
	if n := ch.PostCalls(); n != 6 { // five attempts and the failure notice
		t.Fatalf("%d posts tried, want 6", n)
	}
	if e := runError(t, pool, id); strings.Contains(e, "model timeout:") {
		t.Fatalf("error %q", e)
	}
}
