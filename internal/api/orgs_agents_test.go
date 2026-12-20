package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
)

// The agents of an organization are its administrators': one hands an agent to another member and
// lists it for a service token; a member may not, and an agent of another organization, or one it only
// sees shared, is not found there.
func TestAdministratorsHandAgents(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	jane := login(t, e, p, "jane.doe", "/")
	code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Alpha", "slug": "alpha", "admin": map[string]string{"issuer": p.srv.URL, "subject": "sub-jane.doe", "username": "jane.doe"}})
	alpha, _ := out["id"].(string)
	if code != http.StatusCreated {
		t.Fatalf("create alpha: %d %v", code, out)
	}
	carol := login(t, e, p, "carol", "/")
	if code, _ := jane.in(t, alpha, "POST", "/v1/organization/members", map[string]any{
		"issuer": p.srv.URL, "subject": "sub-carol", "username": "carol", "role": "member"}); code != http.StatusNoContent {
		t.Fatalf("jane adds carol: %d", code)
	}
	_, list := jane.in(t, alpha, "GET", "/v1/organization/members", nil)
	var carolID string
	for _, m := range list["members"].([]any) {
		if mm := m.(map[string]any); mm["username"] == "carol" {
			carolID = mm["account"].(string)
		}
	}
	if _, err := registry.Apply(tenant.With(tenant.Background(), uuid.MustParse(alpha)), e.pool,
		registry.Agent{Name: "desk", Team: "t"}, "1.0.0", "s", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	// a member hands nothing; the administrator hands the agent to her
	if code, _ := carol.in(t, alpha, "POST", "/v1/agents/desk/transfer", map[string]any{"account": carolID}); code != http.StatusForbidden {
		t.Fatalf("a member transfers: %d", code)
	}
	if code, out := jane.in(t, alpha, "POST", "/v1/agents/desk/transfer", map[string]any{"account": carolID}); code != http.StatusOK {
		t.Fatalf("the administrator transfers: %d %v", code, out)
	}
	if code, out := jane.in(t, alpha, "PUT", "/v1/tokens/hook/agents/desk", nil); code != http.StatusOK || out["on"] != true {
		t.Fatalf("the administrator lists desk for a token: %d %v", code, out)
	}
	// builder of the default organization is seen in alpha, not given from it
	if code, _ := jane.in(t, alpha, "PUT", "/v1/tokens/hook/agents/builder", nil); code != http.StatusNotFound {
		t.Fatalf("a token for an agent of another organization: %d", code)
	}
	// the operator in its own organization does not find the agent of alpha
	if code, _ := call(t, e, "POST", "/v1/agents/desk/transfer", "platform-token", map[string]any{"account": carolID}); code != http.StatusNotFound {
		t.Fatalf("the operator transfers an agent of alpha from the default organization: %d", code)
	}
}
