package entitlement_test

import (
	"errors"
	"testing"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/tenant"
)

// T077 and T078 of spec 021: the effective state is the stricter of the admin's and the resolver's,
// the admin's on a tie; a failing resolver gives its last state, or active – a failure never stops.
func TestOrgStateStricterAndFailure(t *testing.T) {
	ctx := tenant.Background()
	res := entitlementtest.NewResolver()
	p, st, _ := withOverrides(t, res)
	org := access.DefaultOrg
	by := audit.Actor{Name: "test"}

	if got := p.OrgState(ctx, org); got.State != entitlement.Active || got.Source != "" {
		t.Fatalf("at first: %+v", got)
	}
	// a resolver that fails before it ever answered: active
	res.Fail(errors.New("down"))
	if got := p.OrgState(ctx, org); got.State != entitlement.Active {
		t.Fatalf("a failure without a last answer: %+v", got)
	}
	res.Fail(nil)
	res.SetState(org, entitlement.ReadOnly)
	if got := p.OrgState(ctx, org); got.State != entitlement.ReadOnly || got.Source != "resolver" || got.Admin != entitlement.Active {
		t.Fatalf("read only by the resolver: %+v", got)
	}
	// the last answer stands while the resolver fails
	res.Fail(errors.New("down"))
	if got := p.OrgState(ctx, org); got.State != entitlement.ReadOnly {
		t.Fatalf("the last answer: %+v", got)
	}
	res.Fail(nil)

	// a tie is the admin's, with the reason
	if err := st.SetState(ctx, org, by, entitlement.ReadOnly, "audit week"); err != nil {
		t.Fatal(err)
	}
	if got := p.OrgState(ctx, org); got.State != entitlement.ReadOnly || got.Source != "admin" || got.Reason != "audit week" {
		t.Fatalf("a tie: %+v", got)
	}
	// the stricter wins: the resolver stops
	res.SetState(org, entitlement.Stopped)
	if got := p.OrgState(ctx, org); got.State != entitlement.Stopped || got.Source != "resolver" || got.Reason != "" {
		t.Fatalf("the resolver stricter: %+v", got)
	}
	if d := denied(p.Managed(ctx, org)); d == nil || d.Reason != "org_state" || d.State != entitlement.Stopped {
		t.Fatalf("a managing action in a stopped organization: %+v", d)
	}
	res.SetState(org, entitlement.Active)
	if err := st.SetState(ctx, org, by, entitlement.Active, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Managed(ctx, org); err != nil {
		t.Fatalf("back to active: %v", err)
	}
}

// The open build with every organization active holds nothing and asks nothing.
func TestOpenBuildHoldsNothing(t *testing.T) {
	ctx := tenant.Background()
	p, st, _ := withOverrides(t, entitlement.OSS{})
	if p.Holds() {
		t.Fatal("the open build holds")
	}
	if err := st.SetState(ctx, access.DefaultOrg, audit.Actor{Name: "test"}, entitlement.Stopped, "unpaid"); err != nil {
		t.Fatal(err)
	}
	if !p.Holds() {
		t.Fatal("a stopped organization is not held")
	}
	if got := p.OrgState(ctx, access.DefaultOrg); got.State != entitlement.Stopped || got.Source != "admin" || got.Reason != "unpaid" {
		t.Fatalf("stopped by the admin: %+v", got)
	}
}
