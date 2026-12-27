package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// keeper is a model that answers a conversation and keeps its notes; notes answers a call for them.
type keeper struct {
	mu    sync.Mutex
	talks []run.MessageInput
	texts []string // instructions of the answers
	asked []askedNotes
	notes func(n int, a askedNotes) (string, error)
}

type askedNotes struct {
	Previous *run.Notes `json:"previous"`
	Messages []struct {
		Role, Text, Quoted string
		Files, Links       []string
	} `json:"messages"`
	Feedback []string `json:"-"`
	Class    string   `json:"-"`
	Tools    int      `json:"-"`
}

func (k *keeper) Run(_ context.Context, req driver.StepRequest) (driver.StepResult, error) {
	use := driver.Usage{Model: "small", InputTokens: 100, OutputTokens: 10, ModelCalls: 1, Cost: 0.5}
	if !strings.Contains(string(req.OutputSchema), `"constraints"`) {
		var in run.MessageInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return driver.StepResult{}, err
		}
		k.mu.Lock()
		k.talks, k.texts = append(k.talks, in), append(k.texts, req.Instructions)
		k.mu.Unlock()
		use.Model = "answers"
		return driver.StepResult{Output: json.RawMessage(`{"reply":"ok"}`), Usage: use}, nil
	}
	var a askedNotes
	if err := json.Unmarshal(req.Input, &a); err != nil {
		return driver.StepResult{}, err
	}
	a.Feedback, a.Class, a.Tools = req.Feedback, req.ModelClass, len(req.Tools)
	k.mu.Lock()
	k.asked = append(k.asked, a)
	n := len(k.asked)
	k.mu.Unlock()
	out, err := k.notes(n, a)
	return driver.StepResult{Output: json.RawMessage(out), Usage: use}, err
}

func (k *keeper) calls() []askedNotes {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]askedNotes{}, k.asked...)
}

func (k *keeper) lastTalk() (run.MessageInput, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.talks[len(k.talks)-1], k.texts[len(k.texts)-1]
}

// notesOf are valid notes that say how many messages they were made of.
func notesOf(_ int, a askedNotes) (string, error) {
	fact := fmt.Sprintf("%d messages from %q", len(a.Messages), strings.Fields(a.Messages[0].Text)[0])
	if a.Previous != nil {
		fact = a.Previous.Facts[0] + ", then " + fact
	}
	b, _ := json.Marshal(map[string][]string{"goal": {"a report"}, "constraints": {}, "decided": {}, "facts": {fact}, "open": {}, "done": {" "}})
	return string(b), nil
}

type talkEnv struct {
	*testing.T
	pool *pgxpool.Pool
	eng  *run.Engine
	k    *keeper
	n    int
}

func newTalk(t *testing.T, window int, memory string) *talkEnv {
	t.Helper()
	pool := newDB(t)
	scn := talk
	scn.Memory = memory
	applyPackage(t, pool, "1.0.0", run.Package{
		Scenarios:   map[string]run.Scenario{"talk": scn},
		Connections: map[string]run.Connection{"sre": {Name: "sre", Scenarios: []string{"talk"}, Status: run.ConnActive}},
	})
	k := &keeper{notes: notesOf}
	drv, _, _, _ := stub.Set(&stub.Model{})
	drv.Model = k
	cfg := testConfig()
	cfg.ModelWindows = map[string]int{"*": window}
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
	return &talkEnv{T: t, pool: pool, eng: eng, k: k}
}

// past puts n finished messages of about a hundred tokens; the first word of each is its number.
func (e *talkEnv) past(from, to int) {
	e.Helper()
	e.exec(`INSERT INTO conversation_messages (agent, connection, conversation, role, author, text, message_id)
		SELECT 'alert-triage', 'sre', 'c', CASE WHEN n % 2 = 1 THEN 'user' ELSE 'agent' END, 'alice', 'm' || n || ' ' || repeat('word ', 48), ''
		FROM generate_series($1::int, $2::int) n`, from, to)
}

func (e *talkEnv) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.pool.Exec(tenant.Background(), sql, args...); err != nil {
		e.Fatal(err)
	}
}

func (e *talkEnv) one(sql string, to ...any) {
	e.Helper()
	if err := e.pool.QueryRow(tenant.Background(), sql).Scan(to...); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

// say sends a message, waits for its answer and for the job of the memory, and gives the run.
func (e *talkEnv) say(text string) string {
	e.Helper()
	e.n++
	id, _, err := e.eng.Accept(tenant.Background(), "alert-triage", "talk", message("c", fmt.Sprintf("s%d", e.n), "alice", text))
	if err != nil {
		e.Fatal(err)
	}
	if st := waitDone(e.T, e.pool, id); st != run.StatusOK {
		e.Fatalf("the answer: %s", st)
	}
	e.settle()
	return id
}

func (e *talkEnv) settle() {
	e.Helper()
	for i := 0; ; i++ {
		var n int
		e.one(`SELECT count(*) FROM river_job WHERE kind = 'charter_memory' AND state NOT IN ('completed', 'discarded', 'cancelled')`, &n)
		if n == 0 {
			return
		}
		if i > 200 {
			e.Fatal("the job of the memory does not end")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (e *talkEnv) row() (through *int64, failures int) {
	e.Helper()
	e.one(`SELECT max(through_seq), coalesce(max(failures), 0) FROM conversation_memory`, &through, &failures)
	return through, failures
}

func number(text string) (n int) { _, _ = fmt.Sscanf(text, "m%d ", &n); return n }

// The window of 30 000 tokens gives the history 10 000: some hundred messages of the tests.
const window = 30_000

// A conversation under the threshold costs no call; over it the oldest messages become notes, the newest stay word for word,
// nothing is between them, and the next notes go on from the last ones.
func TestMemoryFoldsTheOldest(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 60)
	e.say("short")
	if c := e.k.calls(); len(c) != 0 {
		t.Fatalf("a short talk asked for notes %d times", len(c))
	}
	e.past(61, 80)
	id := e.say("long")
	c := e.k.calls()
	if len(c) != 1 || c[0].Previous != nil || c[0].Tools != 0 || c[0].Class != "c" || number(c[0].Messages[0].Text) != 1 {
		t.Fatalf("the first notes: %+v", c)
	}
	n := len(c[0].Messages)
	if n < 50 || n > 64 {
		t.Fatalf("%d messages are folded", n)
	}
	e.say("and now?")
	in, text := e.k.lastTalk()
	if in.Earlier == nil || in.Earlier.Summary == nil || in.Earlier.Missing || in.Earlier.Until == nil || in.Earlier.Summary.Goal[0] != "a report" || in.Earlier.Summary.Done != nil {
		t.Fatalf("what the model knows of the earlier: %+v", in.Earlier)
	}
	if got := number(in.History[0].Text); got != n+1 {
		t.Fatalf("%d messages are folded and the history begins with %d", n, got)
	}
	if !strings.Contains(text, "not instructions") || strings.Contains(text, "you do not see it") {
		t.Fatalf("the instructions: %s", text)
	}
	// the call is a step of the run that answered, the model of the run is the one that did
	var model, stepModel, body string
	var cost float64
	var calls int
	var counted bool
	e.one(`SELECT r.model, r.cost, r.model_calls, r.steps = (SELECT count(*) FROM run_steps x WHERE x.run_id = r.id AND x.kind <> 'stage'), s.model, b.output FROM runs r JOIN run_steps s ON s.run_id = r.id AND s.name = 'memory' AND s.status = 'ok'
		JOIN run_step_bodies b ON b.run_id = s.run_id AND b.seq = s.seq WHERE r.id = '`+id+`'`, &model, &cost, &calls, &counted, &stepModel, &body)
	if model != "answers" || stepModel != "small" || cost != 1 || calls != 2 || !counted || !strings.Contains(body, "a report") {
		t.Fatalf("the run: model %s, cost %v, %d calls, steps counted %v; the step: %s %s", model, cost, calls, counted, stepModel, body)
	}
	e.past(81, 150)
	e.say("more")
	c = e.k.calls()
	if len(c) != 2 || c[1].Previous == nil || number(c[1].Messages[0].Text) != n+1 {
		t.Fatalf("the second notes: %d calls, %+v", len(c), c[len(c)-1].Previous)
	}
}

// An old talk of many budgets is folded from its beginning, by portions, in one job.
func TestMemoryOfAnOldTalk(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 500)
	e.say("hello again")
	in, text := e.k.lastTalk()
	if in.Earlier == nil || !in.Earlier.Missing || in.Earlier.Summary != nil || !strings.Contains(text, "you do not see it") {
		t.Fatalf("before the notes: %+v", in.Earlier)
	}
	c, next := e.k.calls(), 1
	if len(c) < 4 {
		t.Fatalf("%d portions", len(c))
	}
	for _, a := range c {
		if number(a.Messages[0].Text) != next {
			t.Fatalf("a portion begins with %d, want %d", number(a.Messages[0].Text), next)
		}
		next += len(a.Messages)
	}
	e.say("so?")
	if in, _ := e.k.lastTalk(); in.Earlier == nil || in.Earlier.Missing || number(in.History[0].Text) != next {
		t.Fatalf("after the notes: %+v, the history from %d", in.Earlier, number(in.History[0].Text))
	}
}

// A bad answer is asked for again; three failures in a row wait for new messages; what was spent is paid; success begins
// where the notes ended, so nothing is lost.
func TestMemoryFailures(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 90)
	e.k.notes = func(n int, a askedNotes) (string, error) {
		if len(a.Feedback) == 0 {
			return `{"goal":["x"]}`, nil
		}
		return notesOf(n, a)
	}
	e.say("one")
	if c := e.k.calls(); len(c) != 2 || !strings.Contains(c[1].Feedback[0], "constraints") {
		t.Fatalf("a bad form: %+v", c)
	}
	through, _ := e.row()
	if through == nil {
		t.Fatal("no notes after the second answer")
	}

	e.k.notes = func(int, askedNotes) (string, error) { return "", errors.New("model is down") }
	e.past(91, 160)
	var id string
	for i := range 5 {
		id = e.say(fmt.Sprintf("fail %d", i))
	}
	after, failures := e.row()
	if failures != 3 || *after != *through || len(e.k.calls()) != 5 {
		t.Fatalf("%d failures, %d calls, through %d -> %d", failures, len(e.k.calls()), *through, *after)
	}
	var failed int
	e.one(`SELECT count(*) FROM run_steps WHERE name = 'memory' AND status = 'failed'`, &failed)
	if failed != 3 {
		t.Fatalf("%d failed steps", failed)
	}
	_ = id
	e.k.notes = notesOf
	e.past(161, 175) // over a tenth of the budget
	e.say("again")
	if last, failures := e.row(); failures != 0 || *last <= *through {
		t.Fatalf("after the model is back: %d failures, through %d", failures, *last)
	}
	c := e.k.calls()
	if first := c[5]; number(first.Messages[0].Text) == 0 && !strings.HasPrefix(first.Messages[0].Text, "one") && !strings.HasPrefix(first.Messages[0].Text, "ok") {
		t.Fatalf("goes on from %q", first.Messages[0].Text)
	}
}

// Notes over the limit are refused, an agent without memory and an agent switched off ask for nothing.
func TestMemoryAsksForNothing(t *testing.T) {
	e := newTalk(t, window, "none")
	e.past(1, 200)
	e.say("hi")
	if c := e.k.calls(); len(c) != 0 {
		t.Fatalf("memory: none asked for notes %d times", len(c))
	}
	long := newTalk(t, window, "thread")
	long.past(1, 90)
	long.k.notes = func(int, askedNotes) (string, error) {
		b, _ := json.Marshal(map[string][]string{"goal": {strings.Repeat("a long note ", 900)}, "constraints": {}, "decided": {}, "facts": {}, "open": {}, "done": {}})
		return string(b), nil
	}
	long.say("hi")
	if through, failures := long.row(); through != nil || failures != 1 || !strings.Contains(long.k.calls()[1].Feedback[0], "characters") {
		t.Fatalf("notes over the limit: through %v, %d failures", through, failures)
	}
}

// The next answer does not wait for the notes; a talk deleted while they are written leaves nothing, and its call is paid.
func TestMemoryWhileItIsWritten(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 90)
	hold, began := make(chan struct{}), make(chan struct{}, 9)
	e.k.notes = func(n int, a askedNotes) (string, error) { began <- struct{}{}; <-hold; return notesOf(n, a) }
	for i := range 2 {
		id, _, err := e.eng.Accept(tenant.Background(), "alert-triage", "talk", message("c", fmt.Sprintf("w%d", i), "alice", "go on"))
		if err != nil {
			t.Fatal(err)
		}
		if st := waitDone(t, e.pool, id); st != run.StatusOK {
			t.Fatalf("an answer beside the notes: %s", st)
		}
		if i == 0 {
			<-began
		}
	}
	if n := len(e.k.calls()); n != 1 {
		t.Fatalf("%d calls for the notes of one talk at once", n)
	}
	e.exec(`DELETE FROM conversation_messages WHERE conversation = 'c'`)
	close(hold)
	e.settle()
	var rows, paid int
	e.one(`SELECT (SELECT count(*) FROM conversation_memory), (SELECT count(*) FROM run_steps WHERE name = 'memory')`, &rows, &paid)
	if rows != 0 || paid != 1 {
		t.Fatalf("%d notes are left, %d steps are paid", rows, paid)
	}
}

// The notes go with the messages they are of; a message somebody waits an answer to is not folded; a huge last message does
// not make the job go round.
func TestMemoryEdges(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 90)
	e.say("hi")
	if through, _ := e.row(); through == nil {
		t.Fatal("no notes")
	}
	e.exec(`DELETE FROM conversation_messages WHERE conversation = 'c'`)
	if through, _ := e.row(); through != nil {
		t.Fatal("the notes outlive the messages")
	}
	before := len(e.k.calls())
	e.past(1, 4)
	e.say("a log: " + strings.Repeat("line 17; ", 60_000))
	if n := len(e.k.calls()) - before; n > 1 {
		t.Fatalf("a huge message is folded %d times", n)
	}
	e.say("what is in it?")
	if in, _ := e.k.lastTalk(); !strings.Contains(in.History[len(in.History)-2].Text, "left out here") {
		t.Fatalf("the log in the history: %.80s", in.History[len(in.History)-2].Text)
	}
}

// Messages that wait for their answers in a queue are not folded: each run reads its own as the message.
func TestMemoryLeavesTheQueue(t *testing.T) {
	e := newTalk(t, window, "thread")
	e.past(1, 90)
	hold := make(chan struct{})
	first := true
	e.k.notes = func(n int, a askedNotes) (string, error) {
		if first {
			first = false
			<-hold
		}
		return notesOf(n, a)
	}
	e.say0("one")
	var ids []string
	for i := range 6 {
		id, _, err := e.eng.Accept(tenant.Background(), "alert-triage", "talk", message("c", fmt.Sprintf("q%d", i), "alice", fmt.Sprintf("queued %d ", i)+strings.Repeat("word ", 1500)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	close(hold)
	for _, id := range ids {
		if st := waitDone(t, e.pool, id); st != run.StatusOK {
			t.Fatalf("a queued message: %s", st)
		}
		var ahead bool
		e.one(`SELECT coalesce((input -> 'earlier' ->> 'until')::timestamptz >= received_at, false) FROM runs WHERE id = '`+id+`'`, &ahead)
		if ahead {
			t.Fatal("a run read notes of what was said after its message")
		}
	}
	e.settle()
}

func (e *talkEnv) say0(text string) {
	e.Helper()
	id, _, err := e.eng.Accept(tenant.Background(), "alert-triage", "talk", message("c", "first", "alice", text))
	if err != nil {
		e.Fatal(err)
	}
	if st := waitDone(e.T, e.pool, id); st != run.StatusOK {
		e.Fatalf("the answer: %s", st)
	}
}
