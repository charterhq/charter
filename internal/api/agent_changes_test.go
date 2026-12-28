package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

// soonRetry repeats a failed step at once.
type soonRetry struct{}

func (soonRetry) NextRetry(*rivertype.JobRow) time.Time {
	return time.Now().Add(50 * time.Millisecond)
}

// between is a client of a server that does something after the function was compared and before the change
// is marked, once: what a person may do at the worst moment.
type between struct {
	mu     sync.Mutex
	armed  bool
	listed func()
	call   func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error)
}

type hooked struct {
	tools.Backend
	h *between
}

func (b hooked) List(ctx context.Context, agent string) ([]driver.ToolDef, error) {
	defs, err := b.Backend.List(ctx, agent)
	b.h.mu.Lock()
	armed := b.h.armed
	b.h.armed = false
	b.h.mu.Unlock()
	if armed {
		b.h.listed()
	}
	return defs, err
}

func (b hooked) Call(ctx context.Context, agent, fn string, args json.RawMessage) (json.RawMessage, error) {
	b.h.mu.Lock()
	f := b.h.call
	b.h.mu.Unlock()
	if f != nil && fn == "assign_issue" {
		return f(ctx, b.Backend, fn, args)
	}
	return b.Backend.Call(ctx, agent, fn, args)
}

type changeEnv struct {
	systemEnv
	h *between
}

func newChangeEnv(t *testing.T, status string, target string) *changeEnv {
	t.Helper()
	h := &between{}
	var outputs []string
	for range 5 {
		outputs = append(outputs, fmt.Sprintf(`{"issue_key":%q}`, target))
	}
	return &changeEnv{newSystemEnvWith(t, "    isolated_keys: true\n", status, &stub.Model{Outputs: outputs}, func(b tools.Backend) tools.Backend { return hooked{b, h} }), h}
}

const at = "sorter/systems/tracker"

// connect enters the key of alice and agrees to the change in a mode.
func (e *changeEnv) connect(t *testing.T, mode string) {
	t.Helper()
	code, v, raw := e.do(t, "PUT", at, "alice", key(annaKey))
	if code != 200 {
		t.Fatalf("enter: %d %s", code, raw)
	}
	if code, _, raw = e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": mode}}}); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
}

const origin = "main/tickets: $.issue.key"

// event starts a run by an event about an issue; source is where its key came from, "" when the caller named it.
func (e *changeEnv) event(t *testing.T, issue, source string) string {
	t.Helper()
	id, _, err := e.s.Engine.Accept(tenant.Background(), "sorter", "sort", run.Envelope{DeliveryID: uuid.NewString(), Trigger: run.Trigger{Type: "event", Source: "tickets"}, Connection: "main",
		Object: run.Object{Key: issue}, Initiator: run.Initiator{Kind: "system", ID: "webhook"}, Payload: json.RawMessage(`{"issue_key":"` + issue + `"}`), Webhook: uuid.NewString(), KeySource: source})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e systemEnv) one(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	_ = e.pool.QueryRow(tenant.Background(), sql, args...).Scan(&s)
	return s
}

func soon(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

// done waits for the end of a run: its status and error.
func (e *changeEnv) done(t *testing.T, id string) (status, text string) {
	t.Helper()
	soon(t, "the end of the run", func() bool { return e.one(t, `SELECT state FROM runs WHERE id = $1`, id) == "done" })
	return e.one(t, `SELECT status FROM runs WHERE id = $1`, id), e.one(t, `SELECT coalesce(error, '') FROM runs WHERE id = $1`, id)
}

// wait is the open wait of a run and the fingerprint its answer names.
func (e *changeEnv) wait(t *testing.T, id string) (string, string) {
	t.Helper()
	var w string
	soon(t, "the wait", func() bool {
		w = e.one(t, `SELECT id::text FROM waits WHERE run_id = $1 AND state = 'open'`, id)
		return w != ""
	})
	return w, e.one(t, `SELECT d.fingerprint FROM waits w JOIN drafts d ON d.id = w.draft_id WHERE w.id = $1`, w)
}

func (e *changeEnv) answer(t *testing.T, who, wait, fp, decision string) (int, string) {
	t.Helper()
	return rawCall(t, e.env, "POST", "/v1/waits/"+wait+"/resolve", who, map[string]string{"decision": decision, "fingerprint": fp})
}

func (e *changeEnv) sent() int { return e.srv.Count("assign_issue") }

func (e *changeEnv) outcome(t *testing.T, id string) string {
	return e.one(t, `SELECT outcome || ':' || mode || ':' || target || ':' || approved_by FROM tool_changes WHERE run_id = $1`, id)
}

// The owner sees every change and says yes: one request goes, with their key. Nobody says it for them.
func TestChangeAsked(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	id := e.event(t, "OPS-1", origin)
	w, fp := e.wait(t, id)
	// the wait tells what goes, by the words of the installation
	code, raw := rawCall(t, e.env, "GET", "/v1/waits/"+w, "alice", nil)
	if code != 200 || !strings.Contains(raw, `"function_title":"Assign an issue"`) || !strings.Contains(raw, `"target":"OPS-1"`) || !strings.Contains(raw, `"acts_as":"anna"`) {
		t.Errorf("the wait: %d %s", code, raw)
	}
	// the platform, a stranger, a token of the owner, a button of a chat
	carol := testdb.Account(t, e.pool, "https://idp.example", "sub-carol", "carol")
	e.people["carol"] = testdb.Session(t, e.pool, carol)
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE accounts SET username = username WHERE id = $1`, carol); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"cli-token", "bob", "carol"} {
		if code, raw := e.answer(t, who, w, fp, "approve"); code < 400 {
			t.Errorf("%s approves with the key of alice: %d %s", who, code, raw)
		}
	}
	if err := e.s.Engine.Resolve(tenant.Background(), w, driver.Person{ID: "alice", Login: "alice"}, fp, true); err == nil || !strings.Contains(err.Error(), "in the interface") {
		t.Errorf("a button of a chat: %v", err)
	}
	if err := e.s.Engine.ResolveAsToken(tenant.Background(), w, run.Approver{Name: "alice", Account: e.alice}, fp, true, true); err == nil {
		t.Error("a token of the owner approves")
	}
	// what the list shows is what an answer lets through
	for who, want := range map[string]string{"alice": w, "cli-token": "", "bob": ""} {
		if code, raw := rawCall(t, e.env, "GET", "/v1/waits", who, nil); code != 200 || strings.Contains(raw, w) != (want != "") {
			t.Errorf("the waits of %s: %d %s", who, code, raw)
		}
	}
	if e.sent() != 0 {
		t.Fatal("a change went before the word of the owner")
	}
	if code, raw := e.answer(t, "alice", w, fp, "approve"); code != 200 {
		t.Fatalf("alice: %d %s", code, raw)
	}
	if st, text := e.done(t, id); st != "ok" || e.sent() != 1 {
		t.Fatalf("%s %s, %d requests", st, text, e.sent())
	}
	if o := e.outcome(t, id); o != "done:approval:OPS-1:alice" {
		t.Errorf("the change kept: %s", o)
	}
	ev := e.one(t, `SELECT data::text FROM journal_events WHERE run_id = $1 AND kind = 'tool.change_sent'`, id)
	if !strings.Contains(ev, `"outcome": "done"`) || !strings.Contains(ev, `"on_behalf": "anna"`) || !strings.Contains(ev, `"approved_by": "alice"`) {
		t.Errorf("the journal: %s", ev)
	}
	// a no
	id = e.event(t, "OPS-1", origin)
	w, fp = e.wait(t, id)
	if code, _ := e.answer(t, "alice", w, fp, "reject"); code != 200 {
		t.Fatal(code)
	}
	if st, _ := e.done(t, id); st != "cancelled" || e.sent() != 1 {
		t.Errorf("rejected: %s, %d requests", st, e.sent())
	}
	// the connection taken back: nobody is asked any more
	id = e.event(t, "OPS-1", origin)
	w, _ = e.wait(t, id)
	if code, _, _ := e.do(t, "DELETE", at, "alice", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if st, _ := e.done(t, id); st == "ok" || e.one(t, `SELECT state FROM waits WHERE id = $1`, w) == "open" {
		t.Errorf("a wait outlives the connection: %s", st)
	}
	if n := e.one(t, `SELECT count(*)::text FROM tool_changes`); n != "1" {
		t.Errorf("%s changes kept, want 1", n)
	}
}

// Without asking goes only a change of what the event is about, by a key the system itself wrote. In shadow
// nothing goes at all.
func TestChangeAuto(t *testing.T) {
	for name, tc := range map[string]struct {
		status, target, issue, source, mode string
		goes, asks                          bool
	}{
		"the issue of the event":      {run.ConnActive, "OPS-1", "OPS-1", origin, "auto", true, false},
		"another issue":               {run.ConnActive, "OPS-2", "OPS-1", origin, "auto", false, true},
		"a key of the caller":         {run.ConnActive, "OPS-1", "OPS-1", "", "auto", false, true},
		"a key of another source":     {run.ConnActive, "OPS-1", "OPS-1", "main/other: $.issue.key", "auto", false, true},
		"a map that took other field": {run.ConnActive, "OPS-1", "OPS-1", "main/tickets: $.comment.key", "auto", false, true},
		"asked":                       {run.ConnActive, "OPS-1", "OPS-1", origin, "approval", false, true},
		"shadow":                      {run.ConnShadow, "OPS-1", "OPS-1", origin, "auto", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChangeEnv(t, tc.status, tc.target)
			e.connect(t, tc.mode)
			id := e.event(t, tc.issue, tc.source)
			if tc.asks {
				e.wait(t, id)
			} else if st, text := e.done(t, id); st != "ok" {
				t.Fatalf("%s: %s", st, text)
			}
			if want := map[bool]int{true: 1}[tc.goes]; e.sent() != want {
				t.Errorf("%d requests, want %d", e.sent(), want)
			}
			if tc.goes && e.outcome(t, id) != "done:auto:OPS-1:" {
				t.Errorf("kept: %s", e.outcome(t, id))
			}
		})
	}
}

// What happens after the function was compared and before the change is marked stops it: nothing goes.
func TestChangeStoppedAtTheLastMoment(t *testing.T) {
	ctx := tenant.Background()
	by := audit.Actor{Name: "ops"}
	for name, f := range map[string]func(t *testing.T, e *changeEnv){
		"revoked": func(t *testing.T, e *changeEnv) { e.do(t, "DELETE", at, "alice", nil) },
		"transferred": func(t *testing.T, e *changeEnv) {
			if err := (&registry.Store{Pool: e.pool}).Transfer(ctx, "sorter", e.bob, by); err != nil {
				t.Error(err)
			}
		},
		"agent stopped": func(t *testing.T, e *changeEnv) {
			if code, raw := rawCall(t, e.env, "POST", "/v1/agents/sorter/stop", "alice", map[string]string{"reason": "wait"}); code >= 300 {
				t.Errorf("stop: %d %s", code, raw)
			}
		},
		"system stopped": func(t *testing.T, e *changeEnv) {
			if code, raw := rawCall(t, e.env, "POST", "/v1/systems/tracker/stop", "cli-token", map[string]any{"reason": "wait", "everywhere": true}); code != 204 {
				t.Errorf("stop: %d %s", code, raw)
			}
		},
		"switched off by the owner":   func(t *testing.T, e *changeEnv) { e.flip(t, "alice", "assign_issue", false) },
		"closed by the administrator": func(t *testing.T, e *changeEnv) { e.shut(t, "assign_issue", true) },
		"organization stopped": func(t *testing.T, e *changeEnv) {
			if _, err := e.pool.Exec(tenant.System(ctx, tenant.Installation), `UPDATE organizations SET state = 'stopped', state_reason = 'x'`); err != nil {
				t.Error(err)
			}
		},
		"live turned off": func(t *testing.T, e *changeEnv) {
			if _, err := e.s.Engine.TurnOff(ctx, "sorter", "main", by); err != nil {
				t.Error(err)
			}
		},
		"another mode": func(t *testing.T, e *changeEnv) {
			if _, err := e.pool.Exec(ctx, `UPDATE system_connections SET functions = jsonb_set(functions, '{assign_issue,mode}', '"approval"')`); err != nil {
				t.Error(err)
			}
		},
		"function closed": func(t *testing.T, e *changeEnv) {
			if _, err := e.pool.Exec(ctx, `UPDATE integration_systems SET spec = jsonb_set(spec, '{functions,assign_issue,closed}', 'true')`); err != nil {
				t.Error(err)
			}
		},
		"another key": func(t *testing.T, e *changeEnv) { e.do(t, "PUT", at, "alice", another(borisKey)) },
		"address closed": func(t *testing.T, e *changeEnv) {
			if _, err := e.pool.Exec(ctx, `UPDATE integration_systems SET spec = jsonb_set(spec, '{addresses}', '["https://other.example.com"]')`); err != nil {
				t.Error(err)
			}
		},
		"another source of the target": func(t *testing.T, e *changeEnv) {
			if _, err := e.pool.Exec(ctx, `UPDATE system_connections SET functions = jsonb_set(functions, '{assign_issue,origins}', '["main/other: $.key"]')`); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChangeEnv(t, run.ConnActive, "OPS-1")
			e.connect(t, "auto")
			e.h.listed = func() { f(t, e) }
			e.h.mu.Lock()
			e.h.armed = true
			e.h.mu.Unlock()
			id := e.event(t, "OPS-1", origin)
			if st, text := e.done(t, id); st == "ok" || e.sent() != 0 {
				t.Errorf("%s %s, %d requests", st, text, e.sent())
			}
			if n := e.one(t, `SELECT count(*)::text FROM tool_changes`); n != "0" {
				t.Errorf("%s changes kept of one that never went", n)
			}
		})
	}
	t.Run("somebody else enters a key", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		e.connect(t, "auto")
		e.h.listed = func() {
			if code, _, raw := e.do(t, "PUT", "helper/systems/tracker", "bob", key(borisKey)); code != 200 {
				t.Errorf("bob: %d %s", code, raw)
			}
		}
		e.h.mu.Lock()
		e.h.armed = true
		e.h.mu.Unlock()
		if st, text := e.done(t, e.event(t, "OPS-1", origin)); st != "ok" || e.sent() != 1 {
			t.Errorf("%s %s, %d requests", st, text, e.sent())
		}
	})
}

// A question about a change is about the key it would go with: another key closes it. What was approved is what goes.
func TestChangeAfterApproval(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	id := e.event(t, "OPS-1", origin)
	w, fp := e.wait(t, id)
	code, held, _ := e.do(t, "PUT", at, "alice", another(borisKey))
	if code != 200 || held.of("assign_issue") != "needs_consent:" {
		t.Fatalf("%d %+v", code, held)
	}
	if code, raw := e.answer(t, "alice", w, fp, "approve"); code < 400 {
		t.Fatalf("a closed question is answered: %d %s", code, raw)
	}
	if st, text := e.done(t, id); st == "ok" || e.sent() != 0 {
		t.Errorf("%s %s, %d requests", st, text, e.sent())
	}
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": held.Digest, "functions": map[string]any{"get_issue": map[string]any{}, "assign_issue": map[string]any{"mode": "approval"}}}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	// the owner lets it go without asking meanwhile: what they approved goes
	id = e.event(t, "OPS-1", origin)
	w, fp = e.wait(t, id)
	_, v, _ := e.do(t, "GET", at, "alice", nil)
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": both}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _ := e.answer(t, "alice", w, fp, "approve"); code != 200 {
		t.Fatal(code)
	}
	if st, text := e.done(t, id); st != "ok" || e.sent() != 1 {
		t.Errorf("%s %s, %d requests", st, text, e.sent())
	}
}

// After the mark a change is never repeated: whatever the server says but the answer the installation expects,
// its outcome is not known.
func TestChangeOutcomeUnknown(t *testing.T) {
	// off, 401 and the rest are for the call alone: the list before it is answered
	for name, tc := range map[string]struct {
		call func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error)
		sent int
	}{
		"the answer is lost": {func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
			_, _ = b.Call(ctx, "", fn, args)
			return nil, context.DeadlineExceeded
		}, 1},
		"done, and an error": {func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
			_, _ = b.Call(ctx, "", fn, args)
			return nil, &driver.ToolError{Text: "no right to assign, key " + annaKey}
		}, 1},
		"an answer without what is expected": {func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
			_, _ = b.Call(ctx, "", fn, args)
			return json.RawMessage(`"{\"success\":false,\"error\":\"no right\"}"`), nil
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChangeEnv(t, run.ConnActive, "OPS-1")
			e.calls(tc.call)
			e.connect(t, "auto")
			id := e.event(t, "OPS-1", origin)
			st, text := e.done(t, id)
			if st != "failed" || !strings.Contains(text, "outcome unknown") || strings.Contains(text, "MARK") || e.sent() != tc.sent {
				t.Errorf("%s %s, %d requests", st, text, e.sent())
			}
			if o := e.outcome(t, id); !strings.HasPrefix(o, "unknown:") {
				t.Errorf("kept: %s", o)
			}
		})
	}
	// two attempts of one step: the second finds the mark of the first and does not touch it
	t.Run("another attempt sends it", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		e.connect(t, "auto")
		e.h.listed = func() {
			if _, err := e.pool.Exec(tenant.Background(), `UPDATE drafts SET called_at = now()`); err != nil {
				t.Error(err)
			}
		}
		e.h.mu.Lock()
		e.h.armed = true
		e.h.mu.Unlock()
		id := e.event(t, "OPS-1", origin)
		if st, text := e.done(t, id); st != "failed" || !strings.Contains(text, "outcome unknown") || e.sent() != 0 {
			t.Errorf("%s %s, %d requests", st, text, e.sent())
		}
		if n := e.one(t, `SELECT count(*)::text FROM drafts WHERE called_at IS NOT NULL`); n != "1" {
			t.Errorf("the mark of the other attempt is gone")
		}
	})
	t.Run("no connection, then there is one", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		n := 0
		e.calls(func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
			if n++; n == 1 {
				return nil, driver.ErrNotSent
			}
			return b.Call(ctx, "", fn, args)
		})
		e.connect(t, "auto")
		id := e.event(t, "OPS-1", origin)
		if st, text := e.done(t, id); st != "ok" || e.sent() != 1 || n != 2 {
			t.Errorf("%s %s, %d requests, %d tries", st, text, e.sent(), n)
		}
		if o := e.outcome(t, id); !strings.HasPrefix(o, "done:") {
			t.Errorf("kept: %s", o)
		}
	})
	// the process died after the mark; then the agent was stopped: it is not "stopped before the action"
	t.Run("a mark of a dead process", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		e.connect(t, "approval")
		id := e.event(t, "OPS-1", origin)
		w, fp := e.wait(t, id)
		if _, err := e.pool.Exec(tenant.Background(), `UPDATE drafts SET called_at = now() WHERE run_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if code, raw := e.answer(t, "alice", w, fp, "approve"); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		if st, text := e.done(t, id); st != "failed" || !strings.Contains(text, "outcome unknown") || e.sent() != 0 {
			t.Errorf("%s %s, %d requests", st, text, e.sent())
		}
	})
}

// calls replaces the call of the change; everything else goes to the server.
func (e *changeEnv) calls(f func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error)) {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	e.h.call = f
}

// A system people stopped works for nobody there until it is started; its connections stay.
func TestSystemStop(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	_, v, _ := e.do(t, "PUT", at, "alice", key(annaKey))
	if code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": both}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	stop := func(who, what string, everywhere bool) int {
		code, _ := rawCall(t, e.env, "POST", "/v1/systems/tracker/"+what, who, map[string]any{"reason": "moving", "everywhere": everywhere})
		return code
	}
	if c := stop("alice", "stop", false); c != http.StatusForbidden {
		t.Errorf("an owner stops a system: %d", c)
	}
	if c := stop("cli-token", "stop", false); c != http.StatusNoContent {
		t.Fatalf("stop: %d", c)
	}
	if _, err := e.read("sorter", e.alice); err == nil || !strings.Contains(err.Error(), "is stopped: moving") {
		t.Errorf("a read of a stopped system: %v", err)
	}
	if _, raw := rawCall(t, e.env, "GET", "/v1/systems", "alice", nil); !strings.Contains(raw, `"stopped":true`) {
		t.Errorf("the catalog does not say it: %s", raw)
	}
	if code, _, raw := e.do(t, "GET", at, "alice", nil); code != 200 || !strings.Contains(raw, `"stopped":"moving"`) {
		t.Errorf("the owner is not told: %s", raw)
	}
	if c := stop("cli-token", "resume", true); c != http.StatusConflict {
		t.Errorf("resume of what is not stopped everywhere: %d", c)
	}
	if c := stop("cli-token", "resume", false); c != http.StatusNoContent {
		t.Fatalf("resume: %d", c)
	}
	if _, err := e.read("sorter", e.alice); err != nil {
		t.Errorf("after it was started: %v", err)
	}
	if n := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action IN ('system.stopped', 'system.resumed')`); n != nil {
		var c int
		if err := n.Scan(&c); err != nil || c != 2 {
			t.Errorf("%d records of audit %v", c, err)
		}
	}
}

// A message goes without asking only to whom the owner named: they see the name the system gives.
func TestChangeRecipient(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	tg := accesses.SystemTarget{Agent: "sorter", Owner: e.alice, System: "tracker", Functions: []string{"post_message"}}
	it, err := e.systems.Enter(ctx, by, e.alice, tg, "", map[string]string{"key": annaKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.systems.Agree(ctx, by, tg, it.Digest, map[string]accesses.Choice{"post_message": {Mode: "auto"}}); err == nil || !strings.Contains(err.Error(), "name who gets") {
		t.Fatalf("to anybody without asking: %v", err)
	}
	if it, err = e.systems.Agree(ctx, by, tg, it.Digest, map[string]accesses.Choice{"post_message": {Mode: "auto", Recipient: "c-duty"}}); err != nil || it.Functions[0].Recipient == nil || it.Functions[0].Recipient.Title != "Duty" {
		t.Fatalf("the name of the channel: %+v %v", it, err)
	}
	need := func(to string) (*tools.ActionNeed, error) {
		return e.guard.ActionNeed(ctx, driver.ToolScope{Agent: "sorter", Owner: e.alice, Via: driver.ViaAction, Declared: []string{"tracker.post_message"}}, "tracker.post_message",
			json.RawMessage(`{"channel_id":"`+to+`","text":"hi"}`))
	}
	if n, err := need("c-duty"); err != nil || n.Person || n.Change.RecipientTitle != "Duty" {
		t.Errorf("to whom the owner named: %+v %v", n, err)
	}
	if _, err := need("c-other"); err == nil || !strings.Contains(err.Error(), "write to Duty only") {
		t.Errorf("to somebody else: %v", err)
	}
	if it, err = e.systems.Item(ctx, tg); err != nil {
		t.Fatal(err)
	}
	if _, err = e.systems.Agree(ctx, by, tg, it.Digest, map[string]accesses.Choice{"post_message": {}}); err != nil {
		t.Fatal(err)
	}
	if n, err := need("c-other"); err != nil || !n.Person || n.Change.Recipient != "c-other" {
		t.Errorf("to anybody, asked: %+v %v", n, err)
	}
}

// An event of a webhook: the key its map took from the body is a target, one of a header is not, and an event sent
// by /v1/hooks names nothing.
func TestChangeByWebhook(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "auto")
	code, raw := rawCall(t, e.env, "PUT", "/v1/agents/sorter/webhooks/main/tickets/key", "alice", map[string]any{"mode": "header", "replaces": nil})
	var k struct{ URL, Header, Value, Key string }
	if _ = json.Unmarshal([]byte(raw), &k); code >= 300 || k.URL == "" {
		t.Fatalf("%d %s", code, raw)
	}
	req, _ := http.NewRequest("POST", e.srv0()+k.URL[strings.Index(k.URL, "/v1/"):], strings.NewReader(`{"issue":{"key":"OPS-1"}}`))
	if k.Header != "" {
		req.Header.Set(k.Header, k.Value)
	} else {
		req.Header.Set("Authorization", "Bearer "+k.Key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode >= 300 {
		t.Fatalf("%v %v", res, err)
	}
	_ = res.Body.Close()
	soon(t, "the change", func() bool { return e.sent() == 1 })
	req, _ = http.NewRequest("POST", e.srv0()+"/v1/hooks/sorter/main/tickets", strings.NewReader(`{"issue_key":"OPS-1"}`))
	req.Header.Set("Authorization", "Bearer cli-token")
	req.Header.Set("X-Charter-Object-Key", "OPS-1")
	if res, err = http.DefaultClient.Do(req); err != nil || res.StatusCode >= 300 {
		t.Fatalf("%v %v", res, err)
	}
	_ = res.Body.Close()
	soon(t, "the wait", func() bool { return e.one(t, `SELECT count(*)::text FROM waits WHERE state = 'open'`) == "1" })
	if e.sent() != 1 {
		t.Errorf("%d requests", e.sent())
	}
}

func (e *changeEnv) srv0() string { return e.env.srv.URL }

// A system the core reaches by itself: each owner enters the address of their own one, and the requests of two
// owners at once never mix. An address into an inner network is refused before any request.
func TestConnectorOwnAddress(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice, bob := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice"), testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	for name, owner := range map[string]uuid.UUID{"sorter": alice, "helper": bob} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: name, Team: "t", OwnerID: owner}, "1.0.0", "sha", json.RawMessage(`{"scenarios":{}}`)); err != nil {
			t.Fatal(err)
		}
	}
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
systems:
  - name: jira
    connector: jira
    variant: server
    own_address: true
    functions: {get_issue: {}, assign_issue: {}}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	values, _ := secret.NewValues(pool, bytes.Repeat([]byte{7}, 32), nil)
	masker := secret.NewSet(nil)
	store, _ := secret.NewStore(secret.StoreConfig{Values: values, Masker: masker})
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	// two systems with their own people and keys; the names lead to them by the dialer of the test
	hosts := map[string]*httptest.Server{}
	for host, k := range map[string]string{"one.example.com": annaKey, "two.example.com": borisKey} {
		hosts[host] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+k || r.Host != host {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/myself") {
				_, _ = io.WriteString(w, `{"name":"me","displayName":"`+host+`"}`)
				return
			}
			_, _ = io.WriteString(w, `{"key":"OPS-1","fields":{"summary":"of `+host+`"}}`)
		}))
		defer hosts[host].Close()
	}
	dial := func(y *integration.System, address string, h map[string]string) (tools.Backend, error) {
		tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			return (&net.Dialer{}).DialContext(ctx, network, hosts[host].Listener.Addr().String())
		}}
		return connector.New(y, strings.Replace(address, "https://", "http://", 1), h, &http.Client{Transport: tr})
	}
	systems := &accesses.Systems{Pool: pool, Values: values, Store: store, Live: live.Snapshot, Dial: dial, Sync: live.Sync, Resolver: testResolver(t, map[string]string{
		"one.example.com": "93.184.216.34", "two.example.com": "93.184.216.35", "inner.example.com": "10.0.0.7"})}
	guard := tools.New(tools.Config{Live: live, Store: store, Masker: masker, Systems: dial, Connections: systems})
	enter := func(agent string, owner uuid.UUID, address, k string) error {
		tg := accesses.SystemTarget{Agent: agent, Owner: owner, System: "jira", Functions: []string{"get_issue"}}
		by := audit.Actor{Name: agent, Account: owner, Kind: audit.KindPerson}
		it, err := systems.Enter(ctx, by, owner, tg, address, map[string]string{"key": k})
		if err != nil {
			return err
		}
		_, err = systems.Agree(ctx, by, tg, it.Digest, map[string]accesses.Choice{"get_issue": {}})
		return err
	}
	for address, want := range map[string]string{"https://inner.example.com": "inner", "http://one.example.com": "https://", "https://10.0.0.7": "https://", "": "https://"} {
		if err := enter("sorter", alice, address, annaKey); err == nil {
			t.Errorf("%q is taken", address)
		} else if want == "inner" && !strings.Contains(err.Error(), "does not go") {
			t.Errorf("%q: %v", address, err)
		}
	}
	if err := enter("sorter", alice, "https://one.example.com/", annaKey); err != nil {
		t.Fatal(err)
	}
	if err := enter("helper", bob, "https://two.example.com", borisKey); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 200 {
		agent, owner, want := "sorter", alice, "of one."
		if i%2 == 1 {
			agent, owner, want = "helper", bob, "of two."
		}
		wg.Go(func() {
			out, err := guard.Call(ctx, driver.ToolScope{RunID: uuid.NewString(), Agent: agent, Owner: owner, Via: driver.ViaLoop, Declared: []string{"jira.get_issue"}}, "jira.get_issue", json.RawMessage(`{"issue_key":"OPS-1"}`))
			if err != nil || !strings.Contains(string(out), want) {
				t.Errorf("%s: %s %v", agent, out, err)
			}
		})
	}
	wg.Wait()
}

// testResolver answers names from a table by a DNS server of the test.
func testResolver(t *testing.T, names map[string]string) *net.Resolver {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			h, err := p.Start(buf[:n])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, RecursionAvailable: true})
			_ = b.StartQuestions()
			_ = b.Question(q)
			_ = b.StartAnswers()
			if ip, ok := names[strings.TrimSuffix(q.Name.String(), ".")]; ok && q.Type == dnsmessage.TypeA {
				_ = b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 1}, dnsmessage.AResource{A: [4]byte(net.ParseIP(ip).To4())})
			}
			if out, err := b.Finish(); err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}

// A system nobody but the package knows: the owner connects it in the same card, the agent reads and changes it, each
// change by their word, whatever the package says. Another request under the same name stops until they look again.
func TestOwnSystemChange(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	ctx := tenant.Background()
	var mu sync.Mutex
	var got []string
	trackly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Api-Key") != annaKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			mu.Lock()
			got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
			mu.Unlock()
		}
		_, _ = io.WriteString(w, `{"id":"me"}`)
	}))
	defer trackly.Close()
	*e.direct = func(y *integration.System, _ string, h map[string]string) (tools.Backend, error) {
		return connector.New(y, trackly.URL, h, trackly.Client())
	}
	e.systems.Resolver = testResolver(t, map[string]string{"trackly.example.com": "93.184.216.34"})
	const doc = `title: Trackly
auth: {fields: [{name: key, secret: true}], headers: [{name: X-Api-Key, value: "{key}"}]}
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /v2/me}}
  set_owner: {title: Set the owner, effect: change, undo: true, target: issue_key, input_schema: {type: object, required: [issue_key], properties: {issue_key: {type: string}}}, request: {method: PATCH, path: "/v2/deals/{issue_key}", body: {seen: true}}}
`
	publish := func(version, body string) {
		t.Helper()
		y, bad := integration.ParseOwnSystem("trackly", []byte(body))
		if len(bad) > 0 {
			t.Fatal(bad)
		}
		p := run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act", Action: "trackly.set_owner", Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}}},
			Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort"}, Status: run.ConnActive, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw",
				Event: &eventmap.Spec{Input: map[string]eventmap.Field{"issue_key": {Path: "$.issue.key"}}, ObjectKey: []eventmap.Part{{Path: "$.issue.key"}}}}}}},
			Systems: integration.OwnSystems{"trackly": y}}
		b, _ := json.Marshal(p)
		if _, err := registry.Apply(ctx, e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, version, "sha", b); err != nil {
			t.Fatal(err)
		}
	}
	owners := func(v string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `UPDATE integrations_state SET owners = $1, generation = generation + 1`, v); err != nil {
			t.Fatal(err)
		}
		if err := e.live.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publish("2.0.0", doc)
	const own = "sorter/systems/trackly"
	owners(`{"enabled":true}`)
	if code, v, raw := e.do(t, "GET", own, "alice", nil); code != 200 || v.of("set_owner") != "forbidden:" || !strings.Contains(raw, `"own_address":true`) || !strings.Contains(raw, `"own":true`) ||
		!strings.Contains(raw, `"request":"PATCH /v2/deals/{issue_key} {\"seen\":true}"`) {
		t.Fatalf("changes the installation did not open: %d %s", code, raw)
	}
	owners(`{"enabled":true,"changes":true}`)
	code, v, raw := e.do(t, "PUT", own, "alice", map[string]any{"address": "https://trackly.example.com", "fields": map[string]string{"key": annaKey}})
	if code != 200 || v.of("set_owner") != "needs_consent:" {
		t.Fatalf("enter: %d %s", code, raw)
	}
	// the key stays with the one agent that knows the system, and its owner sees where it is
	for who, want := range map[string]string{"alice": `"own":[{"system":"trackly","agent":"sorter"`, "bob": `"own":[]`} {
		if code, raw := rawCall(t, e.env, "GET", "/v1/me/keys", who, nil); code != 200 || !strings.Contains(raw, `"items":[]`) || !strings.Contains(raw, want) {
			t.Errorf("the keys of %s: %d %s", who, code, raw)
		}
	}
	if code, x, _ := e.do(t, "POST", own+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"set_owner": map[string]any{"mode": "auto"}}}); code != 422 || x.Code != "auto_forbidden" {
		t.Errorf("a system of a package goes by itself: %d %+v", code, x)
	}
	if code, _, raw := e.do(t, "POST", own+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"set_owner": map[string]any{}}}); code != 200 {
		t.Fatalf("agree: %d %s", code, raw)
	}
	id := e.event(t, "OPS-1", origin)
	w, fp := e.wait(t, id)
	if code, raw := e.answer(t, "alice", w, fp, "approve"); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if st, text := e.done(t, id); st != "ok" || len(got) != 1 || got[0] != `PATCH /v2/deals/OPS-1 {"seen":true}` {
		t.Fatalf("%s %s %v", st, text, got)
	}
	// the installation takes the right back between the word of the owner and the request
	id = e.event(t, "OPS-1", origin)
	w, fp = e.wait(t, id)
	owners(`{"enabled":true}`)
	if code, _ := e.answer(t, "alice", w, fp, "approve"); code != 200 {
		t.Fatal(code)
	}
	if st, _ := e.done(t, id); st == "ok" || len(got) != 1 {
		t.Errorf("closed: %s %v", st, got)
	}
	owners(`{"enabled":true,"changes":true}`)
	// the next version sends something else under the same name
	publish("3.0.0", strings.Replace(doc, "PATCH", "DELETE", 1))
	id = e.event(t, "OPS-1", origin)
	if st, text := e.done(t, id); st == "ok" || !strings.Contains(text, "not what the owner") && !strings.Contains(text, "has not agreed") {
		t.Errorf("another request goes by the old word: %s %s", st, text)
	}
	if len(got) != 1 {
		t.Errorf("requests: %v", got)
	}
}

// The owner who proved their direct messages with the bot is asked there, with buttons: a press counts when the chat
// leads whoever pressed to those very messages, whatever name they carry. Without them there are no buttons.
func TestChangeInDirect(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	ctx := tenant.Background()
	id := e.event(t, "OPS-1", origin)
	w, fp := e.wait(t, id)
	soon(t, "the step to end", func() bool {
		return e.one(t, `SELECT count(*)::text FROM river_job WHERE kind = 'charter_run_step' AND state = 'running'`) == "0"
	})
	if len(e.ch.ApprovalRequests()) != 0 {
		t.Fatal("buttons without the direct messages of the owner")
	}
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "alice", Login: "alice"}, fp, true); !errors.Is(err, driver.ErrNotYours) {
		t.Fatalf("a press in a chat that proves nothing: %v", err)
	}
	prove := func(channel string, by uuid.UUID) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO connection_places (agent, system, channel, confirmed_by, confirmed_at) VALUES ('sorter', 'chat', $1, $2, now())`, channel, by); err != nil {
			t.Fatal(err)
		}
	}
	// a channel of a team, and the messages of somebody else: neither tells that the owner presses
	prove("team", e.alice)
	prove("dm-bob", e.alice)
	prove("dm-alice", e.bob)
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "alice", Login: "alice"}, fp, true); !errors.Is(err, driver.ErrNotYours) {
		t.Fatalf("not proved by the owner: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE connection_places SET confirmed_by = $1 WHERE channel = 'dm-alice'`, e.alice); err != nil {
		t.Fatal(err)
	}
	id = e.event(t, "OPS-1", origin)
	w, fp = e.wait(t, id)
	soon(t, "the buttons", func() bool { return len(e.ch.ApprovalRequests()) == 1 })
	r := e.ch.ApprovalRequests()[0]
	if r.Target.Channel != "dm-alice" || r.WaitID != w || r.Fingerprint != fp || len(r.Identities) != 0 || !strings.Contains(r.Text, "Assign an issue · Tracker · OPS-1") || !strings.Contains(r.Text, `"issue_key": "OPS-1"`) {
		t.Errorf("asked: %+v", r)
	}
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "bob", Login: "bob"}, fp, true); !errors.Is(err, driver.ErrNotYours) {
		t.Errorf("somebody else presses: %v", err)
	}
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "bob", Login: "bob"}, fp, false); !errors.Is(err, driver.ErrNotYours) {
		t.Errorf("somebody else says no: %v", err)
	}
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "alice", Login: "alice"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if st, text := e.done(t, id); st != "ok" || e.sent() != 1 || e.outcome(t, id) != "done:approval:OPS-1:alice" {
		t.Errorf("%s %s, %d requests, %s", st, text, e.sent(), e.outcome(t, id))
	}

	// another bot: the owner is asked in their direct messages with it, and is known by the id and not by the login
	e.ch.SetBot("next")
	id = e.event(t, "OPS-1", origin)
	w, fp = e.wait(t, id)
	soon(t, "the buttons of the next bot", func() bool { return len(e.ch.ApprovalRequests()) == 2 })
	if at := e.ch.ApprovalRequests()[1].Target.Channel; at != "dm-alice-of-next" {
		t.Errorf("asked in %s", at)
	}
	for _, by := range []driver.Person{{ID: "bob", Login: "alice"}, {Login: "alice"}} {
		if err := e.s.Engine.Resolve(ctx, w, by, fp, true); !errors.Is(err, driver.ErrNotYours) {
			t.Errorf("%+v presses: %v", by, err)
		}
	}
	if err := e.s.Engine.Resolve(ctx, w, driver.Person{ID: "alice", Login: "alice.new"}, fp, true); err != nil {
		t.Fatal(err)
	}
	if st, text := e.done(t, id); st != "ok" || e.sent() != 2 {
		t.Errorf("%s %s, %d requests", st, text, e.sent())
	}
}

// What the owner takes back holds at once, for the version that works while the next one waits for its grant; what
// they add waits with that version.
func TestChangeNarrowedAtOnce(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "auto")
	ctx := tenant.Background()
	// the next version acts in one more place: the connection stays on the version before
	p := run.Package{Scenarios: map[string]run.Scenario{
		"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act", Action: "tracker.assign_issue", Tools: []string{"tracker.get_issue"}, Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}},
		"tell": {Name: "tell", Level: 3, ModelClass: "c", Autonomy: "act", Action: "tracker.post_message", Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}}},
		Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort", "tell"}, Status: run.ConnActive, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw",
			Event: &eventmap.Spec{Input: map[string]eventmap.Field{"issue_key": {Path: "$.issue.key"}}, ObjectKey: []eventmap.Part{{Path: "$.issue.key"}}}}}}}}
	b, _ := json.Marshal(p)
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "2.0.0", "sha", "", b, registry.Origin{PublishedBy: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if cv, err := run.ConnectionVersion(ctx, e.pool, "sorter", "main"); err != nil || cv.Latest {
		t.Fatalf("the version has to wait here: %+v %v", cv.Pending, err)
	}
	set := func(assign, post string) string {
		t.Helper()
		_, v, _ := e.do(t, "GET", at, "alice", nil)
		code, _, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{},
			"assign_issue": map[string]any{"mode": assign}, "post_message": map[string]any{"mode": post}}})
		if code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		return raw
	}
	if raw := set("approval", "approval"); !strings.Contains(raw, `"waits":true`) {
		t.Errorf("the owner is not told what waits: %s", raw)
	}
	id := e.event(t, "OPS-1", origin)
	e.wait(t, id) // the version that works asks already
	if e.sent() != 0 {
		t.Fatal("it went without the word of the owner")
	}
	if n := e.one(t, `SELECT (functions ? 'post_message')::text FROM system_connections`); n != "false" {
		t.Error("what was added is in force before its version")
	}
	// more than before waits: the version that works goes on asking
	set("auto", "approval")
	id = e.event(t, "OPS-1", origin)
	e.wait(t, id)
	if _, err := e.s.Engine.GrantConnection(ctx, "sorter", "main", run.GrantRequest{Version: "2.0.0"}, audit.Actor{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	if m := e.one(t, `SELECT functions -> 'assign_issue' ->> 'mode' FROM system_connections WHERE waiting IS NULL`); m != "auto" {
		t.Errorf("with its version in force: %q", m)
	}
}

// A key entered for a draft that was published or archived meanwhile is not kept for nobody.
func TestEnterForGoneDraft(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	ctx := tenant.Background()
	object := uuid.New()
	if _, err := e.pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, title, agent_version_id, created_by, archived_at)
		SELECT $1, 'sorter', 'main', 'k', 'x', id, 'alice', now() FROM agent_versions WHERE agent = 'sorter' LIMIT 1`, object); err != nil {
		t.Fatal(err)
	}
	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	tg := accesses.SystemTarget{Agent: "new", Object: object, Owner: e.alice, System: "tracker", Functions: []string{"get_issue"}}
	if _, err := e.systems.Enter(ctx, by, e.alice, tg, "", map[string]string{"key": annaKey}); err == nil || !strings.Contains(err.Error(), "published or archived") {
		t.Fatalf("%v", err)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values WHERE name LIKE 'sys-%'`); n != "0" {
		t.Errorf("%s keys of nobody", n)
	}
}

// A server that may mix keys serves one owner: the mark is not taken off while two have it connected.
func TestIsolationTakenBack(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	for who, agent := range map[string]string{"alice": "sorter", "bob": "helper"} {
		k := map[string]string{"alice": annaKey, "bob": borisKey}[who]
		if code, _, raw := e.do(t, "PUT", agent+"/systems/tracker", who, key(k)); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
	}
	apply := func() error {
		_, err := integration.Apply(tenant.Background(), e.pool, []byte(strings.Replace(e.file, "    isolated_keys: true\n", "", 1)), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{})
		return err
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "several owners") {
		t.Fatalf("%v", err)
	}
	if code, _, _ := e.do(t, "DELETE", "helper/systems/tracker", "bob", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if err := apply(); err == nil {
		t.Fatal("the key bob keeps is not counted")
	}
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/me/keys/"+e.one(t, `SELECT id::text FROM system_keys WHERE account_id = $1`, e.bob), "bob", nil); code != http.StatusNoContent {
		t.Fatalf("%d %s", code, raw)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
}

// A core that stops and has no time left makes the change of an owner whole or not at all: on its way it ends with
// its outcome known, not marked yet it does not go, and whoever takes the step finds nothing in doubt.
func TestChangeWhileTheCoreStops(t *testing.T) {
	leave := func(e *changeEnv) <-chan error {
		ended := make(chan error, 1)
		soft, expire := context.WithCancel(context.Background())
		expire()
		go func() {
			ctx, cancel := context.WithTimeout(tenant.Background(), 30*time.Second)
			defer cancel()
			ended <- e.s.Engine.Drain(ctx, soft)
		}()
		time.Sleep(300 * time.Millisecond)
		return ended
	}
	left := func(t *testing.T, ended <-chan error) {
		t.Helper()
		select {
		case err := <-ended:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the core does not stop")
		}
	}
	const job = `SELECT state::text || ' ' || attempt FROM river_job WHERE kind = 'charter_run_step' AND args ->> 'run_id' = $1 ORDER BY id DESC LIMIT 1`

	t.Run("on its way", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		e.connect(t, "auto")
		ends := make(chan (<-chan error), 1)
		e.calls(func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
			ends <- leave(e)
			if ctx.Err() != nil {
				t.Errorf("the change was cut: %v", context.Cause(ctx))
			}
			return b.Call(ctx, "", fn, args)
		})
		id := e.event(t, "OPS-1", origin)
		left(t, <-ends)
		if got := e.outcome(t, id); !strings.HasPrefix(got, "done:") || e.sent() != 1 {
			t.Fatalf("outcome %q, sent %d", got, e.sent())
		}
		if state := e.one(t, `SELECT state FROM runs WHERE id = $1`, id); state != "responding" && state != "recording" && state != "done" {
			t.Fatalf("the run stays at %q", state)
		}
	})
	t.Run("before the mark", func(t *testing.T) {
		e := newChangeEnv(t, run.ConnActive, "OPS-1")
		e.connect(t, "auto")
		ends := make(chan (<-chan error), 1)
		e.h.mu.Lock()
		e.h.armed, e.h.listed = true, func() { ends <- leave(e) }
		e.h.mu.Unlock()
		id := e.event(t, "OPS-1", origin)
		left(t, <-ends)
		if n := e.one(t, `SELECT count(*)::text FROM tool_changes WHERE run_id = $1`, id); n != "0" || e.sent() != 0 {
			t.Fatalf("%s marks, sent %d", n, e.sent())
		}
		if n := e.one(t, `SELECT count(*)::text FROM drafts WHERE run_id = $1 AND called_at IS NOT NULL`, id); n != "0" {
			t.Fatal("the draft is marked as called")
		}
		if got := e.one(t, job, id); got != "available 0" {
			t.Fatalf("the step is %q", got)
		}
	})
}

// Nobody is asked about a change that would go with the key of a person who was removed: the question closes, a yes
// changes nothing.
func TestChangeOwnerLeaves(t *testing.T) {
	e := newChangeEnv(t, run.ConnActive, "OPS-1")
	e.connect(t, "approval")
	id := e.event(t, "OPS-1", origin)
	w, fp := e.wait(t, id)
	if code, raw := rawCall(t, e.env, "DELETE", "/v1/organization/members/"+e.alice.String(), "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, raw)
	}
	if s := e.one(t, `SELECT state FROM waits WHERE id = $1::uuid`, w); s == "open" {
		t.Error("the question is still open")
	}
	if code, raw := e.answer(t, "alice", w, fp, "approve"); code < 400 {
		t.Errorf("who left approves: %d %s", code, raw)
	}
	if n := e.sent(); n != 0 {
		t.Errorf("%d changes went", n)
	}
}
