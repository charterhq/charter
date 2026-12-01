package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/run"
)

// A new object made from another one takes its state by the marks of the schema: a skipped field
// stays empty, a set field takes the value of the mark, the rest is copied. Only people with a role on
// the source or the platform clone it, and the copy is the caller's.
func TestCloneObject(t *testing.T) {
	pool := newDB(t)
	p := builderPackage()
	p.Object.Schema = strings.Replace(strings.Replace(intakeSchema,
		`"notes":{"type":"string"},`, `"notes":{"type":"string","x-charter-clone":"skip"},`, 1),
		`"trigger":{"type":"string","title":"Trigger","description":"What starts it?"},`,
		`"trigger":{"type":"string","title":"Trigger","description":"What starts it?","x-charter-clone":{"set":"to be confirmed"}},`, 1)
	applyPackage(t, pool, "1.0.0", p)
	eng, _, _, _ := startEngine(t, pool, &stub.Model{})
	ctx := context.Background()
	src, _ := eng.CreateObject(ctx, "alert-triage", "platform", "first", map[string]any{"team": "sre"}, "alice")
	if _, err := eng.EditState(ctx, src.ID, map[string]run.FieldEdit{
		"work":    {Value: json.RawMessage(`"triage alerts"`), Rev: 0},
		"trigger": {Value: json.RawMessage(`"a new alert"`), Rev: 0},
		"notes":   {Value: json.RawMessage(`"old remarks"`), Rev: 0},
		"cases":   {Value: json.RawMessage(`[{"id":"c1","came":"disk"},{"id":"c2","came":"cpu"}]`), Rev: 0},
	}, "alice"); err != nil {
		t.Fatal(err)
	}

	v, err := eng.CloneObject(ctx, "alert-triage", "platform", "second", src.ID, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID == src.ID || v.State["work"] != "triage alerts" || v.State["trigger"] != "to be confirmed" || v.State["notes"] != nil ||
		len(v.State["cases"].([]any)) != 2 || v.Attrs["team"] != "sre" || v.Members[0].Person != "alice" {
		t.Fatalf("clone %+v", v.State)
	}
	if _, err := eng.CloneObject(ctx, "alert-triage", "platform", "x", src.ID, "bob", false); !errors.Is(err, run.ErrObjectNotFound) {
		t.Fatalf("a stranger: %v", err)
	}
	if _, err := eng.CloneObject(ctx, "alert-triage", "platform", "x", src.ID, "carol", true); err != nil {
		t.Fatalf("the platform: %v", err)
	}
	if _, err := eng.CloneObject(ctx, "other-agent", "platform", "x", src.ID, "alice", false); !errors.Is(err, run.ErrCloneOther) {
		t.Fatalf("another agent: %v", err)
	}
}
