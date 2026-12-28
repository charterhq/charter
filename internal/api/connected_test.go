package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// connectedBench is a draft of alice in whose conversation the model asked for the systems of asks in one answer.
type connectedBench struct {
	systemEnv
	id, conv, asked string
	model           *stub.Model
}

func newConnectedBench(t *testing.T, asks ...string) connectedBench {
	t.Helper()
	var calls []driver.StepEvent
	for _, a := range asks {
		id := uuid.NewString()
		calls = append(calls, driver.StepEvent{Kind: driver.ToolCalled, ID: id, Tool: run.ConnectTool, Input: json.RawMessage(a)},
			driver.StepEvent{Kind: driver.ToolAnswered, ID: id, Tool: run.ConnectTool, Output: json.RawMessage(`{"kind":"system","state":"no_access"}`)})
	}
	model := &stub.Model{Outputs: []string{`{}`}, Steps: [][]driver.StepEvent{calls}}
	e, id := connectEnvWith(t, nil, model)
	ctx := tenant.Background()
	// a second system beside the tracker, on the same server
	head, rest, _ := strings.Cut(e.file, "  - name: tracker\n")
	file := head + "  - name: tracker\n" + rest + "  - name: board\n" + strings.Replace(rest, "title: Tracker", "title: Board", 1)
	if _, err := integration.Apply(ctx, e.pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	if err := e.live.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	conv, _, err := e.s.Engine.OpenConversation(ctx, id, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	b := connectedBench{systemEnv: e, id: id, conv: conv.ID, model: model}
	b.asked = b.say(t, "connect them")
	return b
}

func (b connectedBench) say(t *testing.T, text string) string {
	t.Helper()
	said, _, _, err := b.s.Engine.Say(tenant.Background(), b.id, b.conv, uuid.NewString(), "alice", nil, text, run.Attachments{Account: b.alice})
	if err != nil {
		t.Fatal(err)
	}
	b.done(t, said)
	return said
}

func (b connectedBench) done(t *testing.T, id string) {
	t.Helper()
	soon(t, "the end of the run", func() bool { return b.one(t, `SELECT state FROM runs WHERE id = $1`, id) == "done" })
}

// key enters the key of a system, agree gives the word of the owner.
func (b connectedBench) at(system, what, functions string) string {
	return "ticket-triage/systems/" + system + what + "?object=" + b.id + "&functions=" + functions
}

func (b connectedBench) key(t *testing.T, system, functions string) string {
	t.Helper()
	code, v, raw := b.do(t, "PUT", b.at(system, "", functions), "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("the key of %s: %d %s", system, code, raw)
	}
	return v.Digest
}

func (b connectedBench) agree(t *testing.T, system, functions, digest string) {
	t.Helper()
	fns := map[string]any{}
	for _, f := range strings.Split(functions, ",") {
		fns[f] = map[string]any{}
	}
	if code, _, raw := b.do(t, "POST", b.at(system, "/consent", functions), "alice", map[string]any{"digest": digest, "functions": fns}); code != 200 {
		t.Errorf("the word about %s: %d %s", system, code, raw)
	}
}

func (b connectedBench) turns(t *testing.T) string {
	t.Helper()
	return b.one(t, `SELECT count(*)::text FROM conversation_messages WHERE role = 'user' AND message_id LIKE 'connected:%'`)
}

const (
	askTracker = `{"kind":"system","name":"tracker","functions":[{"name":"get_issue"}]}`
	askBoard   = `{"kind":"system","name":"board","functions":[{"name":"get_issue"}]}`
)

// The last connection an answer asked for gives the agent its turn, once, by the person who made it.
func TestConnectedGoesOn(t *testing.T) {
	b := newConnectedBench(t, askTracker, askBoard)
	b.agree(t, "tracker", "get_issue", b.key(t, "tracker", "get_issue"))
	if n := b.turns(t); n != "0" {
		t.Fatalf("a part of them is enough: %s turns", n)
	}
	digest := b.key(t, "board", "get_issue")
	if n := b.turns(t); n != "0" {
		t.Fatalf("a key without the word of the owner is enough: %s turns", n)
	}
	b.agree(t, "board", "get_issue", digest)
	if n := b.turns(t); n != "1" {
		t.Fatalf("%s turns after the last of them", n)
	}
	id := b.one(t, `SELECT run_id::text FROM conversation_messages WHERE message_id = 'connected:' || $1`, b.asked)
	b.done(t, id)
	if got := b.one(t, `SELECT author || ' ' || text || ' ' || (parts -> 0 ->> 'name') || ' ' || (parts -> 0 -> 'data' -> 'items' -> 1 ->> 'title') FROM conversation_messages WHERE run_id = $1 AND role = 'user'`, id); got != `alice [Charter: connected: tracker, board. All you asked for is there and allowed, do not ask for it again: say so in one sentence and go on with the next step.] connected Board` {
		t.Errorf("the message: %s", got)
	}
	if got := b.one(t, `SELECT envelope -> 'initiator' ->> 'account' FROM runs WHERE id = $1`, id); got != b.alice.String() {
		t.Errorf("on whose behalf: %s", got)
	}
	if in := string(b.model.Inputs[len(b.model.Inputs)-1]); !strings.Contains(in, "[Charter: connected: tracker, board.") {
		t.Errorf("the model is not told: %s", in)
	}
	// looked at again: nothing new to go on with
	if code, _, raw := b.do(t, "POST", b.at("board", "/check", "get_issue"), "alice", nil); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if n := b.turns(t); n != "1" {
		t.Errorf("%s turns after a check", n)
	}
}

// The card stands before the words of the answer: who is quick connects while they are written, and the turn waits
// for their end.
func TestConnectedWhileAnswering(t *testing.T) {
	b := newConnectedBench(t, askTracker)
	if _, err := b.pool.Exec(tenant.Background(), `UPDATE conversation_messages SET status = 'running' WHERE run_id = $1 AND role = 'agent'`, b.asked); err != nil {
		t.Fatal(err)
	}
	b.agree(t, "tracker", "get_issue", b.key(t, "tracker", "get_issue"))
	if n := b.turns(t); n != "1" {
		t.Errorf("%s turns", n)
	}
}

// Two tabs end it at once: one turn.
func TestConnectedAtOnce(t *testing.T) {
	b := newConnectedBench(t, askTracker, askBoard)
	b.agree(t, "tracker", "get_issue", b.key(t, "tracker", "get_issue"))
	digest := b.key(t, "board", "get_issue")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, _, _ = b.do(t, "POST", b.at("board", "/consent", "get_issue"), "alice", map[string]any{"digest": digest, "functions": map[string]any{"get_issue": map[string]any{}}})
		})
	}
	wg.Wait()
	if n := b.turns(t); n != "1" {
		t.Errorf("%s turns", n)
	}
}

// Nothing begins when the person went on by themselves, when the thread or the draft is put away.
func TestConnectedStays(t *testing.T) {
	for name, before := range map[string]func(t *testing.T, b connectedBench){
		"said something": func(t *testing.T, b connectedBench) { b.say(t, "later") },
		"thread archived": func(t *testing.T, b connectedBench) {
			yes := true
			if _, err := b.s.Engine.UpdateConversation(tenant.Background(), b.id, b.conv, nil, &yes, "alice"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newConnectedBench(t, askTracker)
			before(t, b)
			b.agree(t, "tracker", "get_issue", b.key(t, "tracker", "get_issue"))
			if n := b.turns(t); n != "0" {
				t.Errorf("%s turns", n)
			}
		})
	}
}

// A client does not speak in the name of the core.
func TestConnectedNotSaid(t *testing.T) {
	b := newConnectedBench(t, askTracker)
	code, raw := rawCall(t, b.env, "POST", "/v1/objects/"+b.id+"/conversations/"+b.conv+"/messages", "alice", map[string]any{"message_id": "connected:" + b.asked, "text": "go"})
	if code != http.StatusBadRequest {
		t.Errorf("%d %s", code, raw)
	}
}

// Another value in a key the system no longer takes is a connection made as well: the agent whose card led there goes
// on. Replaced from elsewhere, it starts nobody's turn.
func TestConnectedByReplacedKey(t *testing.T) {
	b := newConnectedBench(t, askTracker)
	b.agree(t, "tracker", "get_issue", b.key(t, "tracker", "get_issue"))
	if n := b.turns(t); n != "1" {
		t.Fatalf("%s turns after the first key", n)
	}
	b.done(t, b.one(t, `SELECT run_id::text FROM conversation_messages WHERE message_id = 'connected:' || $1`, b.asked))
	ctx := tenant.Background()
	if _, err := b.pool.Exec(ctx, `UPDATE system_keys SET state = 'refused'`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.pool.Exec(ctx, `UPDATE system_connections SET state = 'refused'`); err != nil {
		t.Fatal(err)
	}
	b.model.Steps = [][]driver.StepEvent{{{Kind: driver.ToolCalled, ID: "again", Tool: run.ConnectTool, Input: json.RawMessage(askTracker)},
		{Kind: driver.ToolAnswered, ID: "again", Tool: run.ConnectTool, Output: json.RawMessage(`{"kind":"system","name":"tracker","state":"refused"}`)}}}
	b.model.Calls = 0
	b.say(t, "is it all right?")
	at := "/v1/me/keys/" + b.one(t, `SELECT id::text FROM system_keys`)
	if code, raw := rawCall(t, b.env, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if n := b.turns(t); n != "1" {
		t.Fatalf("%s turns after a replacement from the settings", n)
	}
	if code, raw := rawCall(t, b.env, "PUT", at+"?object="+b.id, "alice", key(annaKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if n := b.turns(t); n != "2" {
		t.Errorf("%s turns after a replacement from the card", n)
	}
}
