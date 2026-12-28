package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// newLoopEnv is an agent whose model may assign an issue itself, at most twice a run.
func newLoopEnv(t *testing.T, status, mode string, m *stub.Model) *changeEnv {
	t.Helper()
	h := &between{}
	if len(m.Outputs) == 0 {
		m.Outputs = []string{`{"done":true}`}
	}
	e := &changeEnv{newSystemEnvWith(t, "    isolated_keys: true\n", status, m, func(b tools.Backend) tools.Backend { return hooked{b, h} }), h}
	b, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act",
		Tools: []string{"tracker.get_issue", "tracker.assign_issue"}, Loop: []run.LoopChange{{Function: "tracker.assign_issue", Max: 2}},
		Triggers: []run.Trigger{{Type: "event", Source: "tickets"}}}},
		Connections: map[string]run.Connection{"main": {Name: "main", Scenarios: []string{"sort"}, Status: status, Triggers: map[string]run.ConnectionTrigger{"tickets": {Receiver: "raw",
			Event: &eventmap.Spec{Input: map[string]eventmap.Field{"issue_key": {Path: "$.issue.key"}}, ObjectKey: []eventmap.Part{{Path: "$.issue.key"}}}}}}}})
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "sorter", Team: "t", OwnerID: e.alice}, "1.1.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	e.connect(t, mode)
	return e
}

func assign(issue string) stub.ToolCall {
	return stub.ToolCall{Tool: "tracker.assign_issue", Args: fmt.Sprintf(`{"issue_key":%q}`, issue)}
}

// The model changes what the event is about, looks at it and changes it once more; no other issue, and no third time.
func TestLoopChange(t *testing.T) {
	look := stub.ToolCall{Tool: "tracker.get_issue", Args: `{"issue_key":"OPS-1"}`}
	m := &stub.Model{ToolCalls: [][]stub.ToolCall{{assign("OPS-2"), assign("OPS-1"), look, assign("OPS-1"), assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "auto", m)
	id := e.event(t, "OPS-1", origin)
	if st, text := e.done(t, id); st != "ok" {
		t.Fatalf("%s: %s", st, text)
	}
	r := m.ToolResults[0]
	if !strings.Contains(r[0], "only OPS-1") || !strings.Contains(r[1], `"key"`) || !strings.Contains(r[3], `"key"`) || !strings.Contains(r[4], "at most 2 times") {
		t.Errorf("the model was told: %q", r)
	}
	if n := e.one(t, `SELECT changes_done || ' of ' || changes_total FROM runs WHERE id = $1`, id); n != "2 of 2" {
		t.Errorf("counted %s", n)
	}
	if e.sent() != 2 || e.one(t, `SELECT count(*)::text FROM tool_changes WHERE run_id = $1 AND outcome = 'done' AND mode = 'auto' AND target = 'OPS-1'`, id) != "2" {
		t.Errorf("%d requests", e.sent())
	}
}

// Nothing goes when a person wants to look first, when nothing says what the run is about, and in shadow.
func TestLoopChangeNotOffered(t *testing.T) {
	for name, tc := range map[string]struct{ status, mode, source, note, told string }{
		"asked":               {run.ConnActive, "approval", origin, "see every such change", "a person has to look"},
		"a key of the caller": {run.ConnActive, "auto", "", "nothing says what", "a person has to look"},
		"shadow":              {run.ConnShadow, "auto", origin, "", "in shadow"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &stub.Model{ToolCalls: [][]stub.ToolCall{{assign("OPS-1")}}}
			e := newLoopEnv(t, tc.status, tc.mode, m)
			if st, text := e.done(t, e.event(t, "OPS-1", tc.source)); st != "ok" {
				t.Fatalf("%s: %s", st, text)
			}
			if e.sent() != 0 || !strings.Contains(m.ToolResults[0][0], tc.told) {
				t.Errorf("%d requests, told %q", e.sent(), m.ToolResults[0])
			}
			if notes := fmt.Sprint(m.Lists[0]); tc.note != "" && !strings.Contains(notes, tc.note) || tc.note == "" && !strings.Contains(fmt.Sprint(m.Defs[0]), "assign_issue") {
				t.Errorf("offered %v, notes %s", m.Defs[0], notes)
			}
		})
	}
}

// A new attempt does not make a change again: the same call gets the answer of the first, and what was read before the
// change has to be read again.
func TestLoopChangeOnceOverAttempts(t *testing.T) {
	look := stub.ToolCall{Tool: "tracker.get_issue", Args: `{"issue_key":"OPS-1"}`}
	m := &stub.Model{Errors: []error{errors.New("the model broke off")}, ToolCalls: [][]stub.ToolCall{{look, assign("OPS-1")}, {assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "auto", m)
	if st, text := e.done(t, e.event(t, "OPS-1", origin)); st != "ok" {
		t.Fatalf("%s: %s", st, text)
	}
	if e.sent() != 1 || !strings.Contains(m.ToolResults[1][0], "already done") {
		t.Errorf("%d requests, told %q", e.sent(), m.ToolResults[1])
	}
	if len(m.Done[1]) != 1 || m.Done[1][0].Tool != "tracker.assign_issue" {
		t.Errorf("the new attempt knows of %v", m.Done[1])
	}
	if len(m.Read[1]) != 1 || !m.Read[1][0].Bare || strings.Contains(m.Read[1][0].Text, "seen by") {
		t.Errorf("read before the change: %+v", m.Read[1])
	}
}

// An unknown outcome is told to the model and closes the function for that issue: the run goes on, nothing goes again.
func TestLoopChangeUnknown(t *testing.T) {
	m := &stub.Model{Errors: []error{errors.New("the model broke off")}, ToolCalls: [][]stub.ToolCall{{assign("OPS-1"), assign("OPS-1")}, {assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "auto", m)
	calls := 0
	e.h.call = func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
		calls++
		return nil, errors.New("connection reset")
	}
	id := e.event(t, "OPS-1", origin)
	if st, _ := e.done(t, id); st != "partial" { // the model answered, and nobody knows whether the change was made
		t.Errorf("the run ended %s", st)
	}
	code, raw := rawCall(t, e.env, "GET", "/v1/runs/"+id, "alice", nil)
	if raw = strings.ReplaceAll(raw, `": `, `":`); code != 200 || !strings.Contains(raw, `"title":"Assign an issue"`) || !strings.Contains(raw, `"by":"model"`) || !strings.Contains(raw, `"changes_total":1`) || !strings.Contains(raw, `"changes_done":0`) {
		t.Errorf("the run: %d %s", code, raw)
	}
	if n := e.one(t, `SELECT count(*)::text FROM journal_events WHERE run_id = $1 AND kind = 'run.action'`, id); n != "1" {
		t.Errorf("%s events of changes", n)
	}
	if calls != 1 || !strings.Contains(m.ToolResults[0][0], "nobody knows") || !strings.Contains(m.ToolResults[0][1], "unknown outcome") || !strings.Contains(m.ToolResults[1][0], "unknown outcome") {
		t.Errorf("%d requests, told %q", calls, m.ToolResults)
	}
	if o := e.outcome(t, id); !strings.HasPrefix(o, "unknown:") {
		t.Errorf("kept: %s", o)
	}
}

// A person stops the run while a change is on its way: it ends, nothing follows, and the same event does not repeat it.
func TestLoopChangeStopped(t *testing.T) {
	m := &stub.Model{ToolCalls: [][]stub.ToolCall{{assign("OPS-1"), assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "auto", m)
	var id string
	ready, calls := make(chan struct{}), 0
	e.h.call = func(ctx context.Context, b tools.Backend, fn string, args json.RawMessage) (json.RawMessage, error) {
		calls++
		<-ready
		code, raw := rawCall(t, e.env, "POST", "/v1/runs/"+id+"/cancel", "alice", map[string]string{"reason": "enough"})
		if code >= 300 || !strings.Contains(raw, `"stopping":true`) {
			t.Errorf("stop: %d %s", code, raw)
		}
		return b.Call(driver.AtMostOnce(ctx), "", fn, args)
	}
	id = e.event(t, "OPS-1", origin)
	close(ready)
	if st, text := e.done(t, id); st != "cancelled" || !strings.Contains(text, "enough") {
		t.Errorf("%s: %s", st, text)
	}
	if calls != 1 || !strings.HasPrefix(e.outcome(t, id), "done:") {
		t.Errorf("%d requests, kept %s", calls, e.outcome(t, id))
	}
}

// An evaluation offers the change without the word of the owner, keeps what was asked for and sends nothing.
func TestLoopChangeInEvaluation(t *testing.T) {
	m := &stub.Model{ToolCalls: [][]stub.ToolCall{{assign("OPS-1"), assign("OPS-1"), assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "approval", m)
	scn := run.Scenario{Name: "sort", Level: 3, ModelClass: "c", Autonomy: "act", Tools: []string{"tracker.get_issue", "tracker.assign_issue"},
		Loop: []run.LoopChange{{Function: "tracker.assign_issue", Max: 2}}}
	res, err := e.s.Engine.Evaluate(tenant.Background(), "sorter", scn, nil, nil, json.RawMessage(`{"issue_key":"OPS-1"}`), run.EvalOptions{})
	if err != nil || res.Problem != "" {
		t.Fatalf("%v %s", err, res.Problem)
	}
	if e.sent() != 0 || len(res.Midway) != 2 || res.Midway[0].Function != "tracker.assign_issue" || !strings.Contains(m.ToolResults[0][0], "a trial") || !strings.Contains(m.ToolResults[0][2], "at most 2") {
		t.Errorf("%d requests, asked %+v, told %q", e.sent(), res.Midway, m.ToolResults)
	}
	if !strings.Contains(fmt.Sprint(m.Defs[0]), "assign_issue") {
		t.Errorf("offered %v", m.Defs[0])
	}
}

// The model fails after its change: the run fails and says what is changed already.
func TestLoopChangeThenFailure(t *testing.T) {
	m := &stub.Model{Errors: []error{driver.ErrRejected}, ToolCalls: [][]stub.ToolCall{{assign("OPS-1")}}}
	e := newLoopEnv(t, run.ConnActive, "auto", m)
	id := e.event(t, "OPS-1", origin)
	if st, _ := e.done(t, id); st == "ok" || st == "partial" {
		t.Errorf("the run ended %s", st)
	}
	if n := e.one(t, `SELECT changes_done || ' of ' || changes_total FROM runs WHERE id = $1`, id); n != "1 of 1" || e.sent() != 1 {
		t.Errorf("counted %s, %d requests", n, e.sent())
	}
}
