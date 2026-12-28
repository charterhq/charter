package run

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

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

func (f *fakeTrials) Read(_ context.Context, objectID string, owner uuid.UUID, function string, _ json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"function":"` + function + `"}`), nil
}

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

// A read is for the owner of the draft alone and a few times a run; a case of an evaluation says itself what it finds.
func TestTrialPortReads(t *testing.T) {
	ask := func(p trialPort, args string) (string, error) {
		out, err := p.Call(tenant.Background(), TrialTool, json.RawMessage(args))
		return string(out), err
	}
	const read = `{"read":{"function":"crm.deals","args":{"limit":3}}}`
	owner := uuid.New()
	p := trialPort{ScopedTools: &fakeTools{}, trials: &fakeTrials{}, object: "o", reads: new(int), owner: func(context.Context) (uuid.UUID, error) { return owner, nil }}
	for range maxTrialReads {
		if out, err := ask(p, read); err != nil || out != `{"function":"crm.deals"}` {
			t.Fatalf("%s %v", out, err)
		}
	}
	if _, err := ask(p, read); err == nil || !strings.Contains(err.Error(), "no more reads") {
		t.Errorf("over the limit: %v", err)
	}
	if out, err := ask(p, `{}`); err != nil || out != `{"agent":"x"}` {
		t.Errorf("the canaries after it: %s %v", out, err)
	}
	owner, p.reads = uuid.Nil, new(int)
	if _, err := ask(p, read); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("another person: %v", err)
	}
	owner, p.trials = uuid.Max, fixedTrial(`{"read":{"crm.deals":{"outcome":"ok"}}}`)
	if out, err := ask(p, read); err != nil || out != `{"outcome":"ok"}` {
		t.Errorf("a case: %s %v", out, err)
	}
	if out, err := ask(p, `{"read":{"function":"crm.people"}}`); err != nil || !strings.Contains(out, `"denied"`) {
		t.Errorf("not in the case: %s %v", out, err)
	}
}
