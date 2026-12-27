package run

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

type fakeTools struct{ called []string }

func (f *fakeTools) List(context.Context) (driver.ToolList, error) {
	return driver.ToolList{Defs: []driver.ToolDef{{Name: "script.list_deals"}}}, nil
}

func (f *fakeTools) Call(_ context.Context, tool string, _ json.RawMessage) (json.RawMessage, error) {
	f.called = append(f.called, tool)
	return json.RawMessage(`{}`), nil
}

type fakeTrials struct{ object string }

func (f *fakeTrials) Samples(context.Context, []PublishFile, Publication) ([]PublishIntegration, error) {
	return nil, nil
}

func (*fakeTrials) Ready(context.Context, []PublishFile, Publication) error { return nil }

func (*fakeTrials) System(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *fakeTrials) Canary(context.Context, string, string) error { return nil }

func (f *fakeTrials) Trial(_ context.Context, objectID string, _ json.RawMessage) (json.RawMessage, error) {
	f.object = objectID
	return json.RawMessage(`{"agent":"x"}`), nil
}

// The trial is offered beside the tools of the scope and answered by the engine for the object of the run;
// other calls go to the guard, which never sees a built-in function declared.
func TestTrialPort(t *testing.T) {
	inner, trials := &fakeTools{}, &fakeTrials{}
	p := trialPort{ScopedTools: inner, trials: trials, object: "obj-1"}
	l, err := p.List(tenant.Background())
	if err != nil || len(l.Defs) != 2 || l.Defs[1].Name != TrialTool || !l.Defs[1].ReadOnlyHint {
		t.Fatalf("list %+v %v", l, err)
	}
	if out, err := p.Call(tenant.Background(), TrialTool, nil); err != nil || string(out) != `{"agent":"x"}` || trials.object != "obj-1" {
		t.Fatalf("trial %s %v %q", out, err, trials.object)
	}
	if _, _ = p.Call(tenant.Background(), "script.list_deals", nil); !slices.Equal(inner.called, []string{"script.list_deals"}) {
		t.Fatalf("passed on: %v", inner.called)
	}
	if got := declaredTools([]string{"script.list_deals", BuiltinTrial, "jira.get_issue"}); !slices.Equal(got, []string{"script.list_deals", "jira.get_issue"}) {
		t.Fatalf("declared %v", got)
	}
}
