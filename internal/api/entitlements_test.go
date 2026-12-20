package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/entitlement/entitlementtest"
	"github.com/charterhq/charter/internal/tenant"
)

// SC-001 of spec 021, members.add: an organization that takes no more members refuses the first login
// of a new person – no account, no session, the UI is told why; someone already in logs in as before.
func TestMembersAddRefusesLogin(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	res := entitlementtest.NewResolver()
	e.s.Points = entitlement.NewPoints(res, nil)
	login(t, e, p, "jane.doe", "/") // in before the limit
	res.Disable("members.add")

	b := login(t, e, p, "new.person", "/")
	refused := false
	for _, hop := range b.hop {
		refused = refused || strings.Contains(hop, "login_error=entitlement_denied") && strings.Contains(hop, "entitlement=members.add")
	}
	if !refused {
		t.Fatalf("the refusal did not reach the UI: %v", b.hop)
	}
	var n int
	if err := e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM accounts WHERE username = 'new.person'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the refused login left an account: %d %v", n, err)
	}
	if code, _ := b.do(t, "GET", "/v1/me", nil, false); code != http.StatusUnauthorized {
		t.Fatalf("the refused login has a session: %d", code)
	}
	if code, _ := login(t, e, p, "jane.doe", "/").do(t, "GET", "/v1/me", nil, false); code != http.StatusOK {
		t.Fatalf("a member logs in again: %d", code)
	}
}

// GET /v1/entitlements: what the caller may do now; a name the resolver turns off says why; a
// service token reads nothing.
func TestEntitlementsList(t *testing.T) {
	e, _ := setupObjects(t)
	res := entitlementtest.NewResolver()
	e.s.Points = entitlement.NewPoints(res, nil)
	res.Disable("agents.create")
	res.Limit("runs.start", entitlement.Limit{N: 100, Period: entitlement.Day, Per: entitlement.PerOrg})
	code, out := call(t, e, "GET", "/v1/entitlements", "platform-token", nil)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	if org := out["organization"].(map[string]any); org["name"] != "default" {
		t.Fatalf("organization %v", org)
	}
	byName := map[string]map[string]any{}
	for _, it := range out["entitlements"].([]any) {
		m := it.(map[string]any)
		byName[m["name"].(string)] = m
	}
	if len(byName) != len(entitlement.Names()) {
		t.Fatalf("%d names, the registry has %d", len(byName), len(entitlement.Names()))
	}
	if c := byName["agents.create"]; c["allowed"] != false || c["reason"] != "disabled" || c["source"] != "resolver" {
		t.Errorf("agents.create %v", c)
	}
	if r := byName["runs.start"]; r["allowed"] != true || r["kind"] != "meter" || len(r["limits"].([]any)) != 1 ||
		r["limits"].([]any)[0].(map[string]any)["used"] != float64(0) {
		t.Errorf("runs.start %v", r)
	}
	// a limit reached is not available (agents of the service account do not count: the setup has none
	// of a person, so a limit of 0 is reached)
	res.Limit("agents.create", entitlement.Limit{N: 0, Per: entitlement.PerOrg})
	_, out = call(t, e, "GET", "/v1/entitlements", "platform-token", nil)
	for _, it := range out["entitlements"].([]any) {
		if m := it.(map[string]any); m["name"] == "agents.create" && (m["allowed"] != false || m["reason"] != "limit") {
			t.Errorf("agents.create at its limit: %v", m)
		}
	}
	if code, _ := call(t, e, "GET", "/v1/entitlements", "hook-token", nil); code != http.StatusForbidden {
		t.Errorf("a service token: %d", code)
	}
}
