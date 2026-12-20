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
	if code, _ := jane.in(t, alpha, "GET", "/v1/audit?scope=installation", nil); code != http.StatusForbidden {
		t.Fatalf("an administrator reads the log of the installation: %d", code)
	}
	if code, _ := carolLogin.in(t, alpha, "GET", "/v1/audit", nil); code != http.StatusForbidden {
		t.Fatalf("a member reads the log: %d", code)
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
	if d := byAction["request.denied"]; d == nil || d["outcome"] != "denied" || d["actor_name"] != "carol" || d["target"] != "GET /v1/audit" {
		t.Fatalf("the refusal of carol: %v", d)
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
	code, out = call(t, e, "GET", "/v1/audit?scope=installation&limit=200", "platform-token", nil)
	if code != http.StatusOK {
		t.Fatalf("the log of the installation: %d %v", code, out)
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

	// no row keeps a name, a full name or an address of a person
	var carries int
	if err := e.pool.QueryRow(tenant.System(t.Context(), tenant.Installation), `SELECT count(*) FROM audit_log l
		WHERE l::text ILIKE '%jane.doe%' OR l::text ILIKE '%carol%' OR l::text LIKE '%@%'`).Scan(&carries); err != nil || carries != 0 {
		t.Fatalf("rows with a name or an address: %d %v", carries, err)
	}
}
