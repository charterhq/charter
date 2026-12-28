package run_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// canary is a key of a server: long, with characters every escaping changes.
const canary = "canary-0123/4567+89ab=cdef&k"

// canaryForms are the forms of the canary that must be found nowhere: raw, JSON-, URL- and path-escaped,
// and the parts of base64 and base64url that come from it alone, for the three places it can start at.
func canaryForms() []string {
	q, _ := json.Marshal(canary)
	forms := []string{canary, strings.Trim(string(q), `"`), url.QueryEscape(canary), url.PathEscape(canary)}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for pad := range 3 {
			b := append(make([]byte, pad), canary...)
			s := enc.EncodeToString(b)
			start := 0
			if pad > 0 {
				start = 4
			}
			forms = append(forms, s[start:len(b)/3*4])
		}
	}
	return forms
}

// leaks are the forms the canary is put into the inputs of the runs in.
func leaks() []string {
	return []string{canary, url.QueryEscape(canary), base64.StdEncoding.EncodeToString([]byte(canary)),
		base64.URLEncoding.EncodeToString([]byte("a" + canary)), base64.StdEncoding.EncodeToString([]byte("ab" + canary))}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// SC-002: a key of a server, in any of its forms, is found in no store and no channel after 50 runs:
// runs whose input, model output and model errors carry it, tool calls to a server that returns its key
// in the answer, the description of a function and the text of an error, failed actions, conversations
// and transitions of an object.
func TestCanary(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", canary)
	secrets, err := config.Secrets()
	if err != nil {
		t.Fatal(err)
	}
	mask := secret.NewSet(secrets)
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue", "search"}, Mutating: []string{"create_issue", "delete_issue"},
		Keys: map[string]string{"s": canary}, Mode: "echo-key", Errors: map[string]string{"get_issue": "no such issue", "delete_issue": "cannot delete"}})
	pool := newDB(t)

	p := transitionPackage()
	p.Object.Transitions[0].Action = "jira.create_issue"
	tr := p.Scenarios[run.TransitionPrefix+"review"]
	tr.Action = "jira.create_issue"
	p.Scenarios[run.TransitionPrefix+"review"] = tr
	triage := act
	triage.Tools = []string{"jira.search", "jira.get_issue"}
	p.Scenarios["triage"] = triage
	fail := actNow()
	fail.Name, fail.Action = "fail", "jira.delete_issue"
	p.Scenarios["fail"] = fail
	note := advise
	note.Name, note.OutputSchema = "note", json.RawMessage(`{"type":"object","required":["summary"]}`)
	p.Scenarios["note"] = note
	p.Connections["sre"] = run.Connection{Name: "sre", Scenarios: []string{"triage", "fail", "note"}, Status: run.ConnActive}
	applyPackage(t, pool, "1.0.0", p)
	g := guardWith(t, pool, jiraRegistry(jira.URL,
		"  - {agent: alert-triage, server: jira, ref: jira, functions: [create_issue], via: action}\n"+
			"  - {agent: alert-triage, server: jira, ref: jira, functions: [delete_issue], via: action, approval: any}\n"), mask)

	logs := &lockedBuffer{}
	log := slog.New(slog.NewJSONHandler(secret.NewWriter(logs, mask), &slog.HandlerOptions{Level: slog.LevelDebug}))
	spans := tracetest.NewInMemoryExporter()
	var models []*stub.Model
	var shipped []*stub.Journal
	start := func(model *stub.Model) (*run.Engine, *stub.Channel) {
		t.Helper()
		drv, _, ch, j := stub.Set(model)
		drv.Tools = g
		cfg := testConfig()
		cfg.RetryPolicy = nowRetry{}
		cfg.Masker = mask
		cfg.Logger = log
		cfg.Telemetry = telemetry.NewWithExporter(spans)
		eng, err := run.New(pool, drv, cfg)
		if err != nil {
			t.Fatal(err)
		}
		g.SetEvents(eng)
		if err := eng.Start(tenant.Background()); err != nil {
			t.Fatal(err)
		}
		models, shipped = append(models, model), append(shipped, j)
		return eng, ch
	}
	stop := func(eng *run.Engine) {
		ctx, cancel := context.WithTimeout(tenant.Background(), 5*time.Second)
		defer cancel()
		_ = eng.StopAndCancel(ctx)
	}

	ctx := tenant.Background()
	for i := range 50 {
		leak := "leak " + leaks()[i%len(leaks())] + " end"
		env := replied(fmt.Sprintf("d%d", i), fmt.Sprintf("fp%d", i))
		env.Payload = json.RawMessage(`{"note":` + jsonString(leak) + `}`)
		env.Trace = telemetry.New(fmt.Sprintf("00-4bf92f3577b34da6a3ce929d0e0e%04d-00f067aa0ba902b7-01", i))
		switch i % 5 {
		case 0: // the model reads with the tools of the server, the person approves, the action is done
			model := &stub.Model{Outputs: []string{`{"summary":` + jsonString(leak) + `}`},
				ToolCalls: [][]stub.ToolCall{{{Tool: "jira.search", Args: `{"q":` + jsonString(leak) + `}`}, {Tool: "jira.get_issue"}}}}
			eng, ch := start(model)
			id, _, err := eng.Accept(ctx, "alert-triage", "triage", env)
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			waitFor(t, "approval", func() bool {
				if st, status := runState(t, pool, id); st == string(run.Done) {
					t.Fatalf("run %d done before the approval: %s %q", i, status, runError(t, pool, id))
				}
				r, ok := ch.LastApproval()
				return ok && r.RunID == id
			})
			r, _ := ch.LastApproval()
			if err := eng.Resolve(ctx, r.WaitID, driver.Person{ID: "lead", Login: "lead"}, r.Fingerprint, true); err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, id); status != run.StatusOK {
				t.Fatalf("run %d: %s %q", i, status, runError(t, pool, id))
			}
			stop(eng)
		case 1: // the model fails with the secret in the error, then answers
			eng, _ := start(&stub.Model{Outputs: []string{`{"summary":` + jsonString(leak) + `}`},
				Errors: []error{errors.New("bifrost: HTTP 502: " + leak)}})
			id, _, _ := eng.Accept(ctx, "alert-triage", "note", env)
			if status := waitDone(t, pool, id); status != run.StatusOK {
				t.Fatalf("run %d: %s %q", i, status, runError(t, pool, id))
			}
			stop(eng)
		case 2: // the action fails with the key in the error
			eng, _ := start(&stub.Model{Outputs: []string{`{"summary":` + jsonString(leak) + `}`}})
			id, _, _ := eng.Accept(ctx, "alert-triage", "fail", env)
			if status := waitDone(t, pool, id); status != run.StatusFailed {
				t.Fatalf("run %d: %s", i, status)
			}
			stop(eng)
		case 3: // a person says the secret in a conversation, the model repeats it and puts it in the state
			eng, _ := start(&stub.Model{Outputs: []string{`{"reply":` + jsonString(leak) +
				`,"state_ops":[{"op":"set","field":"notes","value":` + jsonString(leak) + `}]}`}})
			obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", fmt.Sprintf("c%d", i), map[string]any{"team": "sre"}, as("alice"))
			conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
			if err != nil {
				t.Fatal(err)
			}
			said, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, leak, run.Attachments{})
			if err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, said); status != run.StatusOK {
				t.Fatalf("run %d: %s %q", i, status, runError(t, pool, said))
			}
			stop(eng)
		case 4: // a transition: the parameters carry the secret, the action answers with the key
			eng, _ := start(&stub.Model{})
			obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", fmt.Sprintf("t%d", i), map[string]any{"team": "sre"}, as("alice"))
			if _, err := eng.SetMembers(ctx, obj.ID, []run.Member{{Person: "alice", Role: "owner"}}, as("alice")); err != nil {
				t.Fatal(err)
			}
			v, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{
				"work":    {Value: json.RawMessage(jsonString(leak))},
				"trigger": {Value: json.RawMessage(`"a new alert"`)},
				"cases":   {Value: json.RawMessage(`[{"id":"c1","came":"disk"},{"id":"c2","came":"cpu"}]`)},
			}, "alice")
			if err != nil {
				t.Fatal(err)
			}
			runID, err := eng.StartTransition(ctx, obj.ID, "review", v.Rev, as("alice"))
			if err != nil {
				t.Fatal(err)
			}
			opened := waitEvent(t, eng, obj.ID, "wait.opened")
			var w run.WaitView
			_ = json.Unmarshal(opened.Data, &w)
			if err := eng.ResolveAsOwner(ctx, w.ID, as("alice"), w.Fingerprint, true, false); err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, runID); status != run.StatusOK {
				t.Fatalf("run %d: %s %q", i, status, runError(t, pool, runID))
			}
			stop(eng)
		}
	}
	if jira.Count("create_issue") == 0 || jira.Count("search") == 0 || jira.Count("get_issue") == 0 || jira.Count("delete_issue") == 0 {
		t.Fatalf("the paths of the server were not all taken: %v", jira.Calls())
	}

	var found []string
	for _, f := range canaryForms() {
		for _, table := range []string{"runs", "run_steps", "run_step_bodies", "run_instructions", "journal_events", "drafts", "objects",
			"object_events", "artifacts", "audit_log", "journal_outbox", "integration_status", "conversation_messages"} {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` t WHERE strpos(t::text, $1) > 0`, f).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				found = append(found, fmt.Sprintf("%s: %d rows with %q", table, n, f))
			}
		}
		if strings.Contains(logs.String(), f) {
			found = append(found, fmt.Sprintf("core log with %q", f))
		}
		for _, s := range spans.GetSpans() {
			if strings.Contains(fmt.Sprintf("%v %v %v %v", s.Name, s.Attributes, s.Status, s.Events), f) {
				found = append(found, fmt.Sprintf("span %s with %q", s.Name, f))
			}
		}
		for i, m := range models {
			if strings.Contains(fmt.Sprintf("%s %v %v", m.Inputs, m.Instructions, m.ToolResults), f) {
				found = append(found, fmt.Sprintf("model request of run %d with %q", i, f))
			}
		}
		for i, j := range shipped {
			if strings.Contains(fmt.Sprintf("%s", j.Records), f) {
				found = append(found, fmt.Sprintf("shipped record of run %d with %q", i, f))
			}
		}
	}
	if len(found) > 0 {
		t.Fatalf("the canary leaked:\n%s", strings.Join(found, "\n"))
	}
	if !strings.Contains(logs.String(), secret.Mask) && len(spans.GetSpans()) == 0 {
		t.Fatal("nothing was logged nor traced: the test checks nothing")
	}
}
