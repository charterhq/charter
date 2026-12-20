package api_test

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// T075 and T082 of spec 021: the platform puts its organization in read_only with a reason; a
// publication and a resume are refused with org_state, reading, overrides and the state itself work;
// back to active, a publication goes through.
func TestOrgStateAPI(t *testing.T) {
	pool := testdb.New(t)
	jane := testdb.Account(t, pool, "https://idp.example.com", "jane-sub", "jane.doe")
	send := overrideServer(t, &api.Server{Pool: pool, Tokens: map[string]string{"ops-token": "ops", "jane-ci-token": "jane-ci"},
		Platform: map[string]bool{"ops": true}, Log: slog.Default()})
	archive, err := pkg.Pack(copyExample(t))
	if err != nil {
		t.Fatal(err)
	}

	code, out := send("ops-token", "GET", "/v1/organization", nil)
	if code != http.StatusOK || out["state"] != "active" || out["effective_state"] != "active" || out["state_source"] != nil || out["name"] != "default" {
		t.Fatalf("organization: %d %v", code, out)
	}
	for body, want := range map[string]string{
		`{"state": "frozen", "reason": "x"}`:  "invalid_state",
		`{"state": "read_only"}`:              "reason_required",
		`{"state": "stopped", "reason": " "}`: "reason_required",
	} {
		if code, out := send("ops-token", "PUT", "/v1/organization/state", []byte(body)); code != http.StatusUnprocessableEntity || out["code"] != want {
			t.Fatalf("%s: %d %v", body, code, out)
		}
	}
	if code, _ := send("jane-ci-token", "PUT", "/v1/organization/state", []byte(`{"state": "read_only", "reason": "x"}`)); code != http.StatusForbidden {
		t.Fatalf("a token that is not the platform sets the state: %d", code)
	}

	code, out = send("ops-token", "PUT", "/v1/organization/state", []byte(`{"state": "read_only", "reason": "audit week"}`))
	if code != http.StatusOK || out["state"] != "read_only" || out["effective_state"] != "read_only" || out["state_source"] != "admin" ||
		out["reason"] != "audit week" || out["state_at"] == nil {
		t.Fatalf("read only: %d %v", code, out)
	}
	code, out = send("ops-token", "POST", "/v1/packages?owner="+jane.String(), archive)
	if code != http.StatusForbidden || out["code"] != "entitlement_denied" || out["reason"] != "org_state" || out["state"] != "read_only" {
		t.Fatalf("a publication in a read only organization: %d %v", code, out)
	}
	if code, out := send("ops-token", "POST", "/v1/agents/ticket-triage/resume", nil); code != http.StatusForbidden || out["reason"] != "org_state" {
		t.Fatalf("a resume in a read only organization: %d %v", code, out)
	}
	// what does not manage agents works
	if code, _ := send("ops-token", "GET", "/v1/agents", nil); code != http.StatusOK {
		t.Fatalf("reading in a read only organization: %d", code)
	}
	if code, _ := send("ops-token", "PUT", "/v1/entitlements/overrides/agents.create", []byte(`{"admin_only": true}`)); code != http.StatusOK {
		t.Fatalf("an override in a read only organization: %d", code)
	}
	if m := entitlementOf(t, send, "ops-token", "agents.create"); m == nil {
		t.Fatal("entitlements in a read only organization")
	}

	if code, out := send("ops-token", "PUT", "/v1/organization/state", []byte(`{"state": "active"}`)); code != http.StatusOK || out["state"] != "active" || out["reason"] != nil {
		t.Fatalf("back to active: %d %v", code, out)
	}
	if code, out := send("ops-token", "POST", "/v1/packages?owner="+jane.String(), archive); code != http.StatusOK {
		t.Fatalf("a publication after the pause: %d %v", code, out)
	}
	var audited int
	if err := pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'organization.state'`).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("audit of the state: %d %v", audited, err)
	}
}
