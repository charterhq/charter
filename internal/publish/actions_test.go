package publish_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/migrations"
)

// A list the installation cannot carry out is not published: too long, a question nobody could answer, or several
// changes while a core that knows nothing of them is at work. One plain change is what every core makes.
func TestCheckActions(t *testing.T) {
	pool, ctx := testdb.New(t), tenant.Background()
	stored := func(q *run.Approval, functions ...string) json.RawMessage {
		s := run.Scenario{Name: "sort", Autonomy: "act"}
		var steps []run.ActionStep
		for i, f := range functions {
			steps = append(steps, run.ActionStep{ID: string(rune('a' + i)), Title: f, Function: f, Input: f, Ask: true})
		}
		s.SetActions(steps, q)
		b, _ := json.Marshal(map[string]any{"scenarios": map[string]run.Scenario{"sort": s}})
		return b
	}
	reg := &integration.Snapshot{SystemOrgs: map[uuid.UUID]string{tenant.DefaultOrg: "default"}, Systems: map[string]*integration.System{"tracker": {Name: "tracker", Title: "Tracker", AnyOrg: true, Functions: map[string]integration.SystemFunction{"comment": {Effect: integration.EffectChange}}}}}
	check := func(what string, raw json.RawMessage, want string) {
		t.Helper()
		err := publish.CheckActionsIn(ctx, pool, raw, access.DefaultAgent("a"), reg, 2)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	two := stored(nil, "tracker.comment", "chat.send")
	check("two", two, "")
	check("three of two", stored(nil, "a.b", "c.d", "e.f"), "at most 2 changes")
	other := &run.Approval{DistinctApprover: true}
	check("another approver", stored(other, "chat.send"), "")
	check("another approver than the owner of the key", stored(other, "chat.send", "tracker.comment"), "who alone agrees")
	if _, err := pool.Exec(ctx, `INSERT INTO core_replicas (id, host, version, schema, state, started_at, seen_at) VALUES ('old', 'h', '0.39.0', $1, 'running', now(), now())`, migrations.ChangeSteps-1); err != nil {
		t.Fatal(err)
	}
	check("beside an earlier core", two, "core_too_old")
	check("one change beside it", stored(nil, "tracker.comment"), "")
	if _, err := pool.Exec(ctx, `UPDATE core_replicas SET seen_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	check("once it is gone", two, "")
}

// A value goes from one step to another only where the installation says it may; an earlier core cannot give it at all.
func TestCheckStepValues(t *testing.T) {
	pool, ctx := testdb.New(t), tenant.Background()
	field := map[string]integration.AnswerField{"key": {Path: "$.key"}, "url": {Path: "$.url"}, "all": {Path: "$.all[*]", List: true}}
	change := func(target, recipient string, creates string) integration.SystemFunction {
		f := integration.SystemFunction{Effect: integration.EffectChange, Answer: field, Creates: creates}
		if target != "" {
			f.Target = []string{target}
		}
		if recipient != "" {
			f.Recipient = &integration.Recipient{Arg: recipient}
		}
		return f
	}
	tracker := &integration.System{Name: "tracker", Title: "Tracker", AnyOrg: true, Functions: map[string]integration.SystemFunction{"create": change("", "", "key"), "label": change("issue", "", "")}}
	chat := &integration.System{Name: "chat", Title: "Chat", AnyOrg: true, Functions: map[string]integration.SystemFunction{"send": change("", "to", ""), "pin": change("message", "", "")}}
	reg := &integration.Snapshot{SystemOrgs: map[uuid.UUID]string{tenant.DefaultOrg: "default"}, Systems: map[string]*integration.System{"tracker": tracker, "chat": chat}}
	check := func(what, first string, second run.ActionStep, want string) {
		t.Helper()
		s := run.Scenario{Name: "sort", Autonomy: "act"}
		second.ID, second.Input = "b", "b"
		s.SetActions([]run.ActionStep{{ID: "a", Function: first, Input: "a"}, second}, nil)
		raw, _ := json.Marshal(map[string]any{"scenarios": map[string]run.Scenario{"sort": s}})
		err := publish.CheckActionsIn(ctx, pool, raw, access.DefaultAgent("a"), reg, 5)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	from := func(fn, arg, ref string) run.ActionStep {
		return run.ActionStep{Function: fn, From: map[string]string{arg: ref}}
	}
	text := func(fn, arg, tmpl string) run.ActionStep {
		return run.ActionStep{Function: fn, Render: map[string]string{arg: tmpl}, Reads: []string{"a.key"}}
	}
	check("the thing it created", "tracker.create", from("tracker.label", "issue", "a.key"), "")
	check("a text", "tracker.create", text("chat.send", "text", "see {{ .steps.a.answer.key }}"), "")
	check("not what it created", "tracker.create", from("tracker.label", "issue", "a.url"), "just created")
	check("a thing of another system", "tracker.create", from("chat.pin", "message", "a.key"), "just created")
	check("a function that creates nothing", "tracker.label", from("tracker.label", "issue", "a.key"), "just created")
	check("who gets it", "tracker.create", from("chat.send", "to", "a.key"), "says who gets the message")
	check("who gets it, by a template", "tracker.create", text("chat.send", "to", "{{ .steps.a.answer.key }}"), "says who gets the message")
	check("a list", "tracker.create", from("chat.send", "text", "a.all"), "has no value all")
	check("no such field", "tracker.create", from("chat.send", "text", "a.nope"), "has no value nope")
	check("a server of the file", "gateway.create", from("chat.send", "text", "a.key"), "only between functions of systems")
	if _, err := pool.Exec(ctx, `INSERT INTO core_replicas (id, host, version, schema, state, started_at, seen_at) VALUES ('old', 'h', '0.40.0', $1, 'running', now(), now())`, migrations.StepValues-1); err != nil {
		t.Fatal(err)
	}
	check("beside an earlier core", "tracker.create", from("tracker.label", "issue", "a.key"), "core_too_old")
	check("a list without values beside it", "tracker.create", run.ActionStep{Function: "chat.send"}, "")
}
