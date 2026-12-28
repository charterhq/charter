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

// What the model may change itself goes with the key of the owner only, together with the list within the limit of a run,
// and not beside a core that would not let it.
func TestCheckChangesMidway(t *testing.T) {
	pool, ctx := testdb.New(t), tenant.Background()
	reg := &integration.Snapshot{SystemOrgs: map[uuid.UUID]string{tenant.DefaultOrg: "default"}, Systems: map[string]*integration.System{"ops": {Name: "ops", Title: "Ops", AnyOrg: true,
		Functions: map[string]integration.SystemFunction{"restart": {Effect: integration.EffectChange}, "note": {Effect: integration.EffectChange}}}}}
	check := func(what string, listed []run.ActionStep, loop []run.LoopChange, want string) {
		t.Helper()
		s := run.Scenario{Name: "mend", Autonomy: "act", Loop: loop}
		s.SetActions(listed, nil)
		raw, _ := json.Marshal(map[string]any{"scenarios": map[string]run.Scenario{"mend": s}})
		err := publish.CheckActionsIn(ctx, pool, raw, access.DefaultAgent("a"), reg, 3)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	note := []run.ActionStep{{ID: "note", Title: "Note", Function: "ops.note"}}
	check("fits", note, []run.LoopChange{{Function: "ops.restart", Max: 2}}, "")
	check("no list", nil, []run.LoopChange{{Function: "ops.restart", Max: 3}}, "")
	check("together too many", note, []run.LoopChange{{Function: "ops.restart", Max: 3}}, "may make 4 changes")
	check("a key of the installation", nil, []run.LoopChange{{Function: "chat.send", Max: 1}}, "does not go with a key of the owner")
	if _, err := pool.Exec(ctx, `INSERT INTO core_replicas (id, host, version, schema, state, started_at, seen_at) VALUES ('old', 'h', '0.41.0', $1, 'running', now(), now())`, migrations.ChangesMidway-1); err != nil {
		t.Fatal(err)
	}
	check("beside an earlier core", nil, []run.LoopChange{{Function: "ops.restart", Max: 1}}, "core_too_old")
}
