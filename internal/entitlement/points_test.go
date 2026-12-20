package entitlement_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/tenant"
)

func denied(err error) *entitlement.Denied {
	var d *entitlement.Denied
	if errors.As(err, &d) {
		return d
	}
	return nil
}

func TestNilPointsAllow(t *testing.T) {
	var p *entitlement.Points
	if err := p.Allowed(tenant.Background(), entitlement.AgentsPublish, entitlement.Subject{}); err != nil {
		t.Fatal(err)
	}
}

// FR-016: a change of the answer holds from the next action, without a restart.
func TestAnswerChangesWithoutRestart(t *testing.T) {
	r := entitlementtest.NewResolver()
	p := entitlement.NewPoints(r, nil)
	ctx, s := tenant.Background(), entitlement.Subject{Org: uuid.New()}
	if err := p.Allowed(ctx, entitlement.AgentsPublish, s); err != nil {
		t.Fatal(err)
	}
	r.Disable("agents.publish")
	if d := denied(p.Allowed(ctx, entitlement.AgentsPublish, s)); d == nil || d.Reason != "disabled" || d.Entitlement != "agents.publish" {
		t.Fatalf("disabled: %+v", d)
	}
	r.Reset()
	if err := p.Allowed(ctx, entitlement.AgentsPublish, s); err != nil {
		t.Fatal(err)
	}
}

// A failing resolver: an error, a panic or no answer in time keep the last answer for the key; without
// one the rule of the name; a resolver that ignores the context holds the action no longer than the
// timeout.
func TestResolverFailure(t *testing.T) {
	ctx := tenant.Background()
	for name, fail := range map[string]func(r *entitlementtest.Resolver){
		"error": func(r *entitlementtest.Resolver) { r.Fail(entitlementtest.ErrDown) },
		"panic": func(r *entitlementtest.Resolver) { r.Panic(true) },
		"slow":  func(r *entitlementtest.Resolver) { r.Delay(300 * time.Millisecond) },
	} {
		t.Run(name, func(t *testing.T) {
			r := entitlementtest.NewResolver()
			p := entitlement.NewPoints(r, nil)
			known, fresh := entitlement.Subject{Org: uuid.New()}, entitlement.Subject{Org: uuid.New()}
			r.Disable("tools.call")
			if denied(p.Allowed(ctx, entitlement.ToolsCall, known)) == nil {
				t.Fatal("the resolver said no")
			}
			fail(r)
			start := time.Now()
			if denied(p.Allowed(ctx, entitlement.ToolsCall, known)) == nil {
				t.Error("the last answer (no) did not stand")
			}
			if took := time.Since(start); took > 200*time.Millisecond {
				t.Errorf("the action waited %s for the resolver", took)
			}
			// without a last answer: the rule of the name, allow for the names of the core
			if err := p.Allowed(ctx, entitlement.ToolsCall, fresh); err != nil {
				t.Errorf("OnFailure allow: %v", err)
			}
		})
	}
}

// A meter limited to nothing is switched off: a new run is refused before anything is counted.
func TestMeterZeroIsOff(t *testing.T) {
	r := entitlementtest.NewResolver()
	p := entitlement.NewPoints(r, nil)
	r.Limit("models.tokens", entitlement.Limit{N: 0, Period: entitlement.Day, Per: entitlement.PerOrg})
	if d := denied(p.Allowed(tenant.Background(), entitlement.ModelsTokens, entitlement.Subject{})); d == nil || d.Reason != "limit" {
		t.Fatalf("a meter at zero: %+v", d)
	}
}
