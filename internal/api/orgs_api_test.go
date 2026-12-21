package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// in sends a request of the UI in organization org ("" – none named); query is added to the path.
func (b *browser) in(t *testing.T, org, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.e.srv.URL+path, rd)
	req.Header.Set("Origin", b.e.srv.URL)
	req.Header.Set("X-Charter-Request", "1")
	if org != "" {
		req.Header.Set("X-Charter-Org", org)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// The roles and the organization of a request (spec 022, S3): the operator makes alpha with jane as
// its administrator; jane adds carol; the organization is named by X-Charter-Org, a change without it
// is refused to a member of several, a member of none finds nothing; members and operators reach their
// own routes only; one person in two tabs sees two organizations apart.
func TestOrganizationsAndRoles(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	jane := login(t, e, p, "jane.doe", "/")
	person := func(user string) map[string]string {
		return map[string]string{"issuer": p.srv.URL, "subject": "sub-" + user, "username": user}
	}
	def := tenant.DefaultOrg.String()

	// the operator makes alpha; the address is one per installation
	code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Alpha", "slug": "alpha", "admin": person("jane.doe")})
	alpha, _ := out["id"].(string)
	if code != http.StatusCreated || alpha == "" {
		t.Fatalf("create alpha: %d %v", code, out)
	}
	if code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Other", "slug": "alpha", "admin": person("jane.doe")}); code != http.StatusConflict || out["code"] != "slug_taken" {
		t.Fatalf("a taken address: %d %v", code, out)
	}
	if code, out := call(t, e, "GET", "/v1/operator/organizations", "platform-token", nil); code != http.StatusOK ||
		len(out["organizations"].([]any)) != 2 {
		t.Fatalf("the list of the operator: %d %v", code, out)
	}

	// jane: a member of the default organization (her first), the administrator of alpha
	code, me := jane.in(t, "", "GET", "/v1/me", nil)
	if code != http.StatusOK || len(me["organizations"].([]any)) != 2 || me["organization"].(map[string]any)["id"] != def ||
		me["role"] != "member" || me["operator"] != false {
		t.Fatalf("me of jane: %d %v", code, me)
	}
	if _, me := jane.in(t, alpha, "GET", "/v1/me", nil); me["organization"].(map[string]any)["slug"] != "alpha" || me["role"] != "admin" {
		t.Fatalf("me of jane in alpha: %v", me)
	}
	// a change without the organization, of a member of two: refused
	if code, out := jane.in(t, "", "POST", "/v1/organization/members", map[string]any{"role": "member"}); code != http.StatusBadRequest ||
		out["code"] != "org_required" {
		t.Fatalf("a change without the organization: %d %v", code, out)
	}
	// the header and the parameter name different organizations
	if code, out := jane.in(t, alpha, "GET", "/v1/me?org="+def, nil); code != http.StatusBadRequest || out["code"] != "org_mismatch" {
		t.Fatalf("header and parameter: %d %v", code, out)
	}
	// a value that is no id names no organization: as one she is no member of
	if code, _ := jane.in(t, "not-an-id", "GET", "/v1/me", nil); code != http.StatusNotFound {
		t.Fatalf("an organization that is no id: %d", code)
	}
	// members of alpha are its administrator's; in the default organization jane administers nothing
	if code, _ := jane.in(t, def, "GET", "/v1/organization/members", nil); code != http.StatusForbidden {
		t.Fatalf("members of the default organization as a member: %d", code)
	}
	if code, out := jane.in(t, alpha, "POST", "/v1/organization/members", map[string]any{
		"issuer": p.srv.URL, "subject": "sub-carol", "username": "carol", "role": "member"}); code != http.StatusNoContent {
		t.Fatalf("jane adds carol: %d %v", code, out)
	}
	code, out = jane.in(t, alpha, "GET", "/v1/organization/members", nil)
	if code != http.StatusOK || len(out["members"].([]any)) != 2 {
		t.Fatalf("members of alpha: %d %v", code, out)
	}
	var janeID, carolID string
	for _, m := range out["members"].([]any) {
		switch mm := m.(map[string]any); mm["username"] {
		case "jane.doe":
			janeID = mm["account"].(string)
		case "carol":
			carolID = mm["account"].(string)
		}
	}
	// the last administrator stays
	if code, out := jane.in(t, alpha, "PUT", "/v1/organization/members/"+janeID, map[string]any{"role": "member"}); code != http.StatusConflict ||
		out["code"] != "last_admin" {
		t.Fatalf("the last administrator steps down: %d %v", code, out)
	}
	if code, _ := jane.in(t, alpha, "DELETE", "/v1/organization/members/"+janeID, nil); code != http.StatusConflict {
		t.Fatalf("the last administrator leaves: %d", code)
	}
	// nor is she added again as a member, which would take her role the same way
	if code, out := jane.in(t, alpha, "POST", "/v1/organization/members", map[string]any{
		"issuer": p.srv.URL, "subject": "sub-jane.doe", "username": "jane.doe", "role": "member"}); code != http.StatusConflict || out["code"] != "last_admin" {
		t.Fatalf("the last administrator added as a member: %d %v", code, out)
	}

	// carol, made by the administrator of alpha: a member of alpha only (two organizations: no one joins
	// the default one by itself)
	carol := login(t, e, p, "carol", "/")
	if _, me := carol.in(t, "", "GET", "/v1/me", nil); len(me["organizations"].([]any)) != 1 || me["organization"].(map[string]any)["id"] != alpha {
		t.Fatalf("me of carol: %v", me)
	}
	if code, _ := carol.in(t, def, "GET", "/v1/agents", nil); code != http.StatusNotFound {
		t.Fatalf("carol in an organization she is no member of: %d", code)
	}
	// a member reaches neither the routes of the administrators nor of the operator
	for _, r := range []struct{ method, path string }{{"GET", "/v1/organization/members"}, {"PUT", "/v1/organization/state"},
		{"GET", "/v1/entitlements/overrides"}, {"GET", "/v1/operator/organizations"}, {"GET", "/v1/secrets"}} {
		if code, _ := carol.in(t, alpha, r.method, r.path, map[string]any{}); code != http.StatusForbidden {
			t.Errorf("%s %s as a member: %d", r.method, r.path, code)
		}
	}
	// an administrator reaches the routes of the organization, not of the operator: the owner of a
	// token is the operator's
	if code, _ := jane.in(t, alpha, "GET", "/v1/entitlements/overrides", nil); code != http.StatusOK {
		t.Fatalf("overrides as the administrator: %d", code)
	}
	for _, r := range []struct{ method, path string }{{"GET", "/v1/operator/organizations"}, {"GET", "/v1/accounts"},
		{"PUT", "/v1/tokens/hook/owner"}, {"GET", "/v1/secrets"}} {
		if code, _ := jane.in(t, alpha, r.method, r.path, map[string]any{"account": carolID}); code != http.StatusForbidden {
			t.Errorf("%s %s as the administrator of alpha: %d", r.method, r.path, code)
		}
	}

	// two tabs of jane: an agent of hers in each organization, each seen in its own only
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	jid := uuid.MustParse(janeID)
	for org, name := range map[string]string{def: "jane-default", alpha: "jane-alpha"} {
		if _, err := registry.Apply(tenant.With(t.Context(), uuid.MustParse(org)), e.pool,
			registry.Agent{Name: name, Team: "t", OwnerID: jid}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
	}
	for org, want := range map[string]string{def: "jane-default", alpha: "jane-alpha"} {
		code, out := jane.in(t, org, "GET", "/v1/agents", nil)
		body, _ := json.Marshal(out)
		other := map[string]string{"jane-default": "jane-alpha", "jane-alpha": "jane-default"}[want]
		if code != http.StatusOK || !strings.Contains(string(body), want) || strings.Contains(string(body), other) {
			t.Errorf("agents of jane in %s: %d %s", org, code, body)
		}
	}

	// the operator sets the state of alpha, which it is no member of
	if code, out := call(t, e, "PUT", "/v1/operator/organizations/"+alpha+"/state", "platform-token",
		map[string]any{"state": "read_only", "reason": "unpaid"}); code != http.StatusOK || out["id"] != alpha {
		t.Fatalf("state of alpha: %d %v", code, out)
	}
	var state string
	if err := e.pool.QueryRow(tenant.System(t.Context(), tenant.Installation), `SELECT state FROM organizations WHERE id = $1`, alpha).
		Scan(&state); err != nil || state != "read_only" {
		t.Fatalf("the state of alpha: %q %v", state, err)
	}
}

// The organization of a bearer token: a service token listed for agents of two organizations names one
// on every request; a token with an owner works in the memberships of its owner.
func TestTokensAndOrganizations(t *testing.T) {
	e := setup(t, advise)
	sys := tenant.System(t.Context(), tenant.Installation)
	beta := uuid.New()
	if _, err := e.pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, 'Beta', 'beta')`, beta); err != nil {
		t.Fatal(err)
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"s": {Name: "s", Level: 1, ModelClass: "c", Autonomy: "advise"}}})
	if _, err := registry.Apply(tenant.With(t.Context(), beta), e.pool, registry.Agent{Name: "beta-agent", Team: "t"}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	e.s.Tokens["svc-token-0123456789"] = "svc"
	for org, agent := range map[uuid.UUID]string{tenant.DefaultOrg: "alert-triage", beta: "beta-agent"} {
		if _, err := e.pool.Exec(tenant.With(t.Context(), org), `INSERT INTO api_token_agents (token, agent, granted_by)
			VALUES ('svc', $1, (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform'))`, agent); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := call(t, e, "GET", "/v1/me", "svc-token-0123456789", nil); code != http.StatusBadRequest || out["code"] != "org_required" {
		t.Fatalf("a token of two organizations without one: %d %v", code, out)
	}
	req := func(org string) int {
		r, _ := http.NewRequest("GET", e.srv.URL+"/v1/me", nil)
		r.Header.Set("Authorization", "Bearer svc-token-0123456789")
		r.Header.Set("X-Charter-Org", org)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := req(beta.String()); code != http.StatusOK {
		t.Fatalf("the token in beta: %d", code)
	}
	if code := req(uuid.NewString()); code != http.StatusNotFound {
		t.Fatalf("the token in an organization of none of its agents: %d", code)
	}
}

// A second organization needs a role of the core the policies hold: under the owner of the
// schema, a superuser here, the operator gets 503 not_pool_ready.
func TestNotPoolReady(t *testing.T) {
	testdb.AsOwner(t)
	e := setup(t, advise)
	code, out := call(t, e, "POST", "/v1/operator/organizations", "cli-token",
		map[string]any{"name": "Alpha", "slug": "alpha", "admin": map[string]string{"issuer": "https://idp.example", "subject": "s", "username": "u"}})
	if code != http.StatusServiceUnavailable || out["code"] != "not_pool_ready" {
		t.Fatalf("%d %v", code, out)
	}
}

// The operator administers the default organization in the list of /v1/me too: the service account of a
// platform token joined it as a member when the migrations moved it in, and the UI reads the role of
// the organization of its tab from that list.
func TestOperatorAdminInList(t *testing.T) {
	e := setup(t, advise)
	sys := tenant.System(t.Context(), tenant.Installation)
	if _, err := e.pool.Exec(sys, `INSERT INTO organization_members (org_id, account_id, role)
		SELECT $1, id, 'member' FROM accounts WHERE issuer = 'charter' AND subject = 'platform'
		ON CONFLICT (org_id, account_id) DO UPDATE SET role = 'member'`, tenant.DefaultOrg); err != nil {
		t.Fatal(err)
	}
	code, me := call(t, e, "GET", "/v1/me", "cli-token", nil)
	if code != http.StatusOK || me["operator"] != true || me["role"] != "admin" {
		t.Fatalf("me of the operator: %d %v", code, me)
	}
	orgs, _ := me["organizations"].([]any)
	if len(orgs) != 1 {
		t.Fatalf("organizations of the operator: %v", me["organizations"])
	}
	if o := orgs[0].(map[string]any); o["id"] != tenant.DefaultOrg.String() || o["role"] != "admin" {
		t.Fatalf("the default organization in the list: %v", o)
	}
	if o := me["organization"].(map[string]any); o["role"] != "admin" {
		t.Fatalf("the organization of the request: %v", o)
	}
}
