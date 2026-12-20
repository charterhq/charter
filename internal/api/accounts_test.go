package api_test

import (
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/tenant"
)

// A person gets one account at the first login, keyed by the issuer and sub of the provider; the
// platform role is given in the core or comes from the group; names in CHARTER_PLATFORM give nothing.
func TestAccountsAtLogin(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	e.s.Platform = map[string]bool{"ops": true, "carol": true} // ops is the platform token, carol a person
	ctx := tenant.Background()
	accountOf := func(sub string) (id, username string) {
		t.Helper()
		if err := e.pool.QueryRow(ctx, `SELECT id, username FROM accounts WHERE issuer = $1 AND subject = $2`, p.srv.URL, sub).
			Scan(&id, &username); err != nil {
			t.Fatalf("account of %s: %v", sub, err)
		}
		return id, username
	}
	countAccounts := func() int {
		var n int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE issuer IN ($1, 'charter')`, p.srv.URL).Scan(&n)
		return n
	}

	jane := login(t, e, p, "jane.doe", "/")
	janeID, _ := accountOf("sub-jane.doe")
	login(t, e, p, "jane.doe", "/")
	if n := countAccounts(); n != 2 { // jane and the service account
		t.Fatalf("accounts after two logins: %d", n)
	}
	// renamed at the provider: the same account under the new name, the session sees it
	p.subs["jane.w"] = "sub-jane.doe"
	jane = login(t, e, p, "jane.w", "/")
	if id, name := accountOf("sub-jane.doe"); id != janeID || name != "jane.w" || countAccounts() != 2 {
		t.Fatalf("renamed: %s %s, %d accounts", id, name, countAccounts())
	}
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["organization"].(map[string]any)["name"] != "default" {
		t.Fatalf("me without the organization: %v", me)
	}
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["account"].(map[string]any)["id"] != janeID {
		t.Fatalf("me: %v", me)
	}

	// a person named in CHARTER_PLATFORM is not the platform
	carol := login(t, e, p, "carol", "/")
	if _, me := carol.do(t, "GET", "/v1/me", nil, false); me["platform"] != false {
		t.Fatalf("carol by name: %v", me)
	}
	if code, _ := carol.do(t, "GET", "/v1/accounts", nil, false); code != http.StatusForbidden {
		t.Fatalf("accounts for a person without the role: %d", code)
	}

	// the first role comes from the platform token
	if code, out := call(t, e, "PUT", "/v1/accounts/"+janeID+"/platform", "platform-token", nil); code != http.StatusOK {
		t.Fatalf("grant by the token: %d %v", code, out)
	}
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["platform"] != true {
		t.Fatalf("jane with the role: %v", me)
	}
	if code, out := jane.do(t, "PUT", "/v1/accounts/"+janeID+"/platform", nil, true); code != http.StatusConflict || out["code"] != "self_grant" {
		t.Fatalf("self grant: %d %v", code, out)
	}
	if code, out := jane.do(t, "DELETE", "/v1/accounts/"+janeID+"/platform", nil, true); code != http.StatusConflict || out["code"] != "self_revoke" {
		t.Fatalf("self revoke: %d %v", code, out)
	}
	carolID, _ := accountOf("sub-carol")
	if code, out := jane.do(t, "PUT", "/v1/accounts/"+carolID+"/platform", nil, true); code != http.StatusOK {
		t.Fatalf("jane grants carol: %d %v", code, out)
	}
	var actor string
	_ = e.pool.QueryRow(tenant.System(ctx, tenant.Installation), `SELECT actor_account FROM audit_log WHERE action = 'account.platform' AND target = $1`, carolID).Scan(&actor)
	if actor != janeID {
		t.Fatalf("the audit names %q as who gave carol the role", actor)
	}
	if code, out := jane.do(t, "DELETE", "/v1/accounts/"+carolID+"/platform", nil, true); code != http.StatusOK {
		t.Fatalf("jane takes it back: %d %v", code, out)
	}
	if _, me := carol.do(t, "GET", "/v1/me", nil, false); me["platform"] != false {
		t.Fatalf("carol after the revoke: %v", me)
	}

	// a member of the platform group does not pin the role in the core for themselves
	p.groups["pat.lee"] = []string{"charter-platform"}
	pat := login(t, e, p, "pat.lee", "/")
	patID, _ := accountOf("sub-pat.lee")
	if code, out := pat.do(t, "PUT", "/v1/accounts/"+patID+"/platform", nil, true); code != http.StatusConflict || out["code"] != "self_grant" {
		t.Fatalf("group member grants self: %d %v", code, out)
	}
	if code, out := jane.do(t, "DELETE", "/v1/accounts/"+patID+"/platform", nil, true); code != http.StatusConflict || out["code"] != "group_role" {
		t.Fatalf("revoke a group role: %d %v", code, out)
	}

	code, list := call(t, e, "GET", "/v1/accounts", "platform-token", nil)
	rows, _ := list["accounts"].([]any)
	if code != http.StatusOK || len(rows) != 6 { // with alice and bob of setupObjects
		t.Fatalf("accounts: %d %v", code, list)
	}
	src := map[string]any{}
	for _, r := range rows {
		m := r.(map[string]any)
		src[m["username"].(string)] = m["platform_source"]
	}
	if src["jane.w"] != "core" || src["pat.lee"] != "group" || src["carol"] != nil || src["platform"] != nil {
		t.Fatalf("platform sources: %v", src)
	}

	// the platform token takes the role from jane: it holds from her next request
	if code, _ := call(t, e, "DELETE", "/v1/accounts/"+janeID+"/platform", "platform-token", nil); code != http.StatusOK {
		t.Fatalf("revoke by the token: %d", code)
	}
	if code, _ := jane.do(t, "GET", "/v1/accounts", nil, false); code != http.StatusForbidden {
		t.Fatalf("jane after the revoke: %d", code)
	}
	for _, id := range []string{"not-a-uuid", "00000000-0000-0000-0000-000000000001"} {
		if code, out := call(t, e, "PUT", "/v1/accounts/"+id+"/platform", "platform-token", nil); code != http.StatusNotFound || out["code"] != "not_found" {
			t.Fatalf("grant to %s: %d %v", id, code, out)
		}
	}
	svcID := ""
	_ = e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'platform'`).Scan(&svcID)
	if code, out := call(t, e, "PUT", "/v1/accounts/"+svcID+"/platform", "platform-token", nil); code != http.StatusUnprocessableEntity ||
		out["code"] != "service_account" {
		t.Fatalf("grant to the service account: %d %v", code, out)
	}
}
