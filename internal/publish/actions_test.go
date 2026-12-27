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
