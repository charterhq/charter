package scripts_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

// A runner that dies in the middle of a call: the replica that gave it the call ends the call as
// aborted, the caller gets aborted at once, not at the deadline.
func TestRunnerDiesMidCall(t *testing.T) {
	pool := testdb.New(t)
	r := newReplica(t, pool)
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	took := make(chan struct{})
	go func() {
		c, _, err := websocket.Dial(ctx, r.url, &websocket.DialOptions{HTTPHeader: map[string][]string{"Authorization": {"Bearer " + tokQA}}})
		if err != nil {
			return
		}
		c.SetReadLimit(runnerproto.MaxStartFrame)
		b, _ := runnerproto.Encode(runnerproto.Frame{T: runnerproto.THello, Instance: uuid.NewString(), Runtimes: []string{"python3"}, Version: "test", Egress: "closed"})
		_ = c.Write(ctx, websocket.MessageText, b)
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		close(took)
		_ = c.CloseNow() // killed: no exit frame, the connection drops
	}()
	waitRunner(t, r.svc, 1)
	start := time.Now()
	out, err := r.svc.Call(tenant.Background(), scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil)
	select {
	case <-took:
	default:
		t.Fatal("the runner never took the call")
	}
	if err != nil || out.Failure != "aborted" || out.Events[len(out.Events)-1].Kind != tools.EventScriptAborted {
		t.Fatalf("a runner died mid-call: %+v %v", out, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the caller waited %s for a dead runner", d)
	}
}

// A replica that took a call and died with it never writes its end: the cleaning of any other replica
// ends the call as aborted once its deadline passes, and the caller on another replica reads that.
func TestReplicaDiesWithCall(t *testing.T) {
	pool := testdb.New(t)
	a := newReplica(t, pool)
	ctx := tenant.Background()
	// the runner of replica B, connected a moment ago
	if _, err := pool.Exec(ctx, `INSERT INTO script_runners (instance, pool, runtimes, version, egress, core, state)
		VALUES ('runner-b', 'qa', '{python3}', 'test', 'closed', 'replica-b', 'idle')`); err != nil {
		t.Fatal(err)
	}
	// replica B takes the call as the listener does and dies: its deadline is already behind
	go func() {
		for i := 0; i < 200; i++ {
			tag, err := pool.Exec(ctx, `UPDATE script_calls SET state = 'running', pool = 'qa', instance = 'runner-b', core = 'replica-b',
				claimed_at = now(), deadline = now() - interval '1 second' WHERE state = 'queued'`)
			if err == nil && tag.RowsAffected() > 0 {
				_ = a.svc.Clean(ctx)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out, err := a.svc.Call(ctx, scope(agentA), fn("f", "python3"), json.RawMessage(`{}`), nil)
	if err != nil || out.Failure != "aborted" {
		t.Fatalf("a replica died with the call: %+v %v", out, err)
	}
	if ev := out.Events[len(out.Events)-1]; ev.Kind != tools.EventScriptAborted || ev.Data["reason"] != "aborted" {
		t.Fatalf("event: %+v", ev)
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM script_calls`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d calls left in the table", left)
	}
}
