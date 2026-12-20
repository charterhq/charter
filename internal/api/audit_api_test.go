package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/tenant"
	"time"
)

// The audit log of spec 022 (US4): a login and a logout are of the installation; the operator makes
// alpha, sets its state and is seen there as the operator of the installation; its administrator reads
// who changed what, by name, and exports it; a member is refused, and the refusal is in the log; no
// row keeps a name or an address of a person.
func TestAuditLog(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	jane := login(t, e, p, "jane.doe", "/")
	carolLogin := login(t, e, p, "carol", "/")

	code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Alpha", "slug": "alpha", "admin": map[string]string{"issuer": p.srv.URL, "subject": "sub-jane.doe", "username": "jane.doe"}})
	alpha, _ := out["id"].(string)
	if code != http.StatusCreated || alpha == "" {
		t.Fatalf("create alpha: %d %v", code, out)
	}
	if code, out := jane.in(t, alpha, "POST", "/v1/organization/members", map[string]any{
		"issuer": p.srv.URL, "subject": "sub-carol", "username": "carol", "role": "member"}); code != http.StatusNoContent {
		t.Fatalf("jane adds carol: %d %v", code, out)
	}
	if code, out := call(t, e, "PUT", "/v1/operator/organizations/"+alpha+"/state", "platform-token",
		map[string]any{"state": "read_only", "reason": "unpaid"}); code != http.StatusOK {
		t.Fatalf("state of alpha: %d %v", code, out)
	}
	// the log of the installation is its operator's; a member reads no log: refused, and the refusal
	// is written
	if code, _ := jane.in(t, alpha, "GET", "/v1/operator/audit", nil); code != http.StatusForbidden {
		t.Fatalf("an administrator reads the log of the installation: %d", code)
	}
	if code, _ := carolLogin.in(t, alpha, "GET", "/v1/audit", nil); code != http.StatusForbidden {
		t.Fatalf("a member reads the log: %d", code)
	}
	if code, _ := carolLogin.in(t, alpha, "PUT", "/v1/organization/state", map[string]any{"state": "read_only", "reason": "x"}); code != http.StatusForbidden {
		t.Fatalf("a member stops the organization: %d", code)
	}

	// the administrator of alpha: the newest first; the operator unnamed; people by name
	code, out = jane.in(t, alpha, "GET", "/v1/audit", nil)
	if code != http.StatusOK {
		t.Fatalf("the log of alpha: %d %v", code, out)
	}
	items := out["items"].([]any)
	byAction := map[string]map[string]any{}
	for _, it := range items {
		row := it.(map[string]any)
		if byAction[row["action"].(string)] == nil {
			byAction[row["action"].(string)] = row
		}
	}
	st := byAction["organization.state"]
	if st == nil || st["actor_kind"] != "operator" || st["actor_name"] != "" || st["actor_account"] != nil || st["actor_token"] != "" ||
		st["org_id"] != alpha {
		t.Fatalf("the operator in the log of alpha: %v", st)
	}
	if c := byAction["organization.create"]; c == nil || c["actor_kind"] != "operator" {
		t.Fatalf("the creation of alpha: %v", c)
	}
	if m := byAction["organization.member"]; m == nil || m["actor_kind"] != "person" || m["actor_name"] != "jane.doe" || m["source"] != "ui" {
		t.Fatalf("carol added by jane: %v", m)
	}
	// a refused change is written, a refused read is not
	denied := 0
	for _, it := range items {
		if it.(map[string]any)["action"] == "request.denied" {
			denied++
		}
	}
	if d := byAction["request.denied"]; denied != 1 || d["outcome"] != "denied" || d["actor_name"] != "carol" || d["target"] != "PUT /v1/organization/state" {
		t.Fatalf("the refusals: %d, %v", denied, d)
	}
	code, out = jane.in(t, alpha, "GET", "/v1/audit?action=organization.&limit=1", nil)
	if code != http.StatusOK || len(out["items"].([]any)) != 1 || out["next"] == nil {
		t.Fatalf("a page of one: %d %v", code, out)
	}

	// the export: NDJSON in the order of commits, each row with its cursor; a transaction still open
	// anywhere on the server holds it back, so it is read until it caught up
	export := func() []map[string]any {
		req, _ := http.NewRequest("GET", e.srv.URL+"/v1/audit/export", nil)
		req.Header.Set("X-Charter-Org", alpha)
		resp, err := jane.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatalf("export: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		var lines []map[string]any
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var row map[string]any
			if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, row)
		}
		return lines
	}
	lines := export()
	for end := time.Now().Add(30 * time.Second); len(lines) < len(items) && time.Now().Before(end); lines = export() {
		time.Sleep(20 * time.Millisecond)
	}
	if len(lines) != len(items) || lines[0]["action"] != "organization.create" || lines[0]["cursor"] == "" {
		t.Fatalf("export of %d rows, feed of %d: %v", len(lines), len(items), lines)
	}

	// logout; the log of the installation, read by its operator, has the logins and the logout
	if code, _ := carolLogin.do(t, "POST", "/v1/auth/logout", nil, true); code != http.StatusOK {
		t.Fatalf("logout: %d", code)
	}
	code, out = call(t, e, "GET", "/v1/operator/audit?limit=200", "platform-token", nil)
	if code != http.StatusOK {
		t.Fatalf("the log of the installation: %d %v", code, out)
	}
	// an operator of the installation whose organization is not the default one reads it the same
	p.groups["pat.lee"] = []string{"charter-platform"}
	if code, out := call(t, e, "POST", "/v1/operator/organizations", "platform-token",
		map[string]any{"name": "Gamma", "slug": "gamma", "admin": map[string]string{"issuer": p.srv.URL, "subject": "sub-pat.lee", "username": "pat.lee"}}); code != http.StatusCreated {
		t.Fatalf("create gamma: %d %v", code, out)
	}
	pat := login(t, e, p, "pat.lee", "/")
	if code, me := pat.in(t, "", "GET", "/v1/me", nil); me["organization"] == nil || me["organization"].(map[string]any)["slug"] != "gamma" {
		t.Fatalf("pat works in gamma: %d %v", code, me)
	}
	if code, log := pat.in(t, "", "GET", "/v1/operator/audit", nil); code != http.StatusOK || len(log["items"].([]any)) == 0 {
		t.Fatalf("the operator in gamma reads the log of the installation: %d %v", code, log)
	}
	seen := map[string]int{}
	for _, it := range out["items"].([]any) {
		row := it.(map[string]any)
		seen[row["action"].(string)]++
		if row["action"] == "auth.logout" && row["actor_name"] != "carol" {
			t.Fatalf("the logout: %v", row)
		}
	}
	if seen["auth.login"] != 2 || seen["auth.logout"] != 1 || seen["organization.state"] != 1 || seen["organization.member"] != 0 {
		t.Fatalf("the log of the installation: %v", seen)
	}

	// each action of this test has its row, of the installation or of alpha
	for action, where := range map[string]string{"auth.login": "", "auth.logout": "", "organization.create": alpha, "organization.member": alpha} {
		var n int
		if err := e.pool.QueryRow(tenant.System(t.Context(), tenant.Installation), `SELECT count(*) FROM audit_log
			WHERE action = $1 AND coalesce(org_id::text, '') = $2`, action, where).Scan(&n); err != nil || n == 0 {
			t.Errorf("%s: %d rows %v", action, n, err)
		}
	}

	// no row keeps a name, a full name or an address of a person
	var carries int
	if err := e.pool.QueryRow(tenant.System(t.Context(), tenant.Installation), `SELECT count(*) FROM audit_log l
		WHERE l::text ILIKE '%jane.doe%' OR l::text ILIKE '%carol%' OR l::text LIKE '%@%'`).Scan(&carries); err != nil || carries != 0 {
		t.Fatalf("rows with a name or an address: %d %v", carries, err)
	}
}
