package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// The core of the release before knows nothing of sign-ins (spec 045). It says that such a key cannot be read and does not
// call it refused, so after a way back and forth the key works; and a key somebody pastes there meanwhile is a pasted one.
func TestNeighborSignIns(t *testing.T) {
	earlier := os.Getenv("CHARTER_NEIGHBOR_AGENTD")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	const token, anna = "token-0123456789", "anna-key-0123456789"
	const master = "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE="
	pool, ctx := testdb.New(t), tenant.Background()
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"whoami"}, Keys: map[string]string{"page": token, "anna": anna}, Answers: map[string]string{"whoami": `{"login":"{key}"}`}})
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	one := func(sql string, args ...any) (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	exec(`INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'admin') ON CONFLICT DO NOTHING`, tenant.DefaultOrg, alice)
	sum := sha256.Sum256([]byte("cookie-of-alice"))
	exec(`INSERT INTO sessions (id, person, subject, account_id, expires_at) VALUES ($1, 'alice', 'sub-alice', $2, now() + interval '1 hour')`, hex.EncodeToString(sum[:]), alice)
	y, field, problem := integration.NewOrgSystem(integration.OrgDraft{Name: "desk", Title: "Desk", URL: srv.URL}, srv.URL)
	if problem != "" {
		t.Fatal(field, problem)
	}
	y.Name = "desk"
	spec, _ := json.Marshal(y)
	exec(`INSERT INTO org_systems (name, spec, keys, proof, added_by, private_at) VALUES ('desk', $1, 'each', 'list', $2, now())`, spec, alice)
	key, client, values := uuid.New(), uuid.New(), "key-"+uuid.NewString()
	exec(`INSERT INTO oauth_clients (id, issuer, auth_url, token_url, client_id, auth_method, redirect_uri, values_name, source) VALUES ($1, 'https://login.example.com', 'https://login.example.com/a', 'https://login.example.com/t', 'c', 'none', 'https://charter.example.com/cb', $2, 'self')`, client, "oac-"+client.String())
	exec(`INSERT INTO system_keys (id, account_id, system, name, values_name, state, org_system, server) SELECT $1, $2, 'desk', 'Desk', $3, 'ok', id, $4 FROM org_systems`, key, alice, values, srv.URL)
	exec(`INSERT INTO key_sign_ins (key_id, values_name, client, resource, renews, expires_at) VALUES ($1, $2, $3, $4, true, now() + interval '1 day')`, key, values, client, srv.URL)
	raw, _ := base64.StdEncoding.DecodeString(master)
	store, err := secret.NewValues(pool, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for f, v := range map[string]string{"access": token, "refresh": "right-0123456789"} {
		if err := store.Set(ctx, tx, values+"-"+f, v, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	const origin = "http://charter.example.com"
	env := append(coreEnv(pool, "http://127.0.0.1:9"), "CHARTER_PUBLIC_URL="+origin, "CHARTER_SECRETS_KEY="+master)
	now, old := startCore(t, buildCore(t), env...), startEarlier(t, earlier, append(env, "CHARTER_TENANT_STRICT=")...)
	call := func(c *coreProcess, method, tail string, body any) (int, string) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, c.url+"/v1/me/keys/"+key.String()+tail, bytes.NewReader(b))
		req.AddCookie(&http.Cookie{Name: "charter_session", Value: "cookie-of-alice"})
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Charter-Request", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(out), token) || strings.Contains(string(out), anna) {
			t.Fatalf("%s shows a value", tail)
		}
		return resp.StatusCode, string(out)
	}
	state := func() string { return one(`SELECT state FROM system_keys WHERE id = $1`, key) }

	if code, out := call(now, "POST", "/check", nil); code != 200 || !strings.Contains(out, `"sign_in":true`) {
		t.Fatalf("this core: %d %s", code, out)
	}
	// before 0.40 there are no systems of an organization, and before 0.39 no keys of people: such a core cannot come near
	if code, _ := call(old, "POST", "/check", nil); code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		if state() != "ok" {
			t.Fatalf("a core that knows no such keys: the key is %s", state())
		}
		t.Skip("the earlier core knows no keys of systems an organization added")
	}
	for range 2 {
		if code, out := call(old, "POST", "/check", nil); code != http.StatusConflict || !strings.Contains(out, "no_value") || state() != "ok" {
			t.Fatalf("the core before: %d %s, the key is %s", code, out, state())
		}
	}
	if code, out := call(now, "POST", "/check", nil); code != 200 {
		t.Fatalf("back again: %d %s", code, out)
	}

	// somebody pastes a key there
	if code, out := call(old, "PUT", "", map[string]any{"fields": map[string]string{"key": anna}, "account": "other"}); code != 200 {
		t.Fatalf("a pasted key: %d %s", code, out)
	}
	var code int
	var out string
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if code, out = call(now, "POST", "/check", nil); code == 200 {
			break
		}
	}
	if code != 200 || strings.Contains(out, `"sign_in":true`) || state() != "ok" {
		t.Fatalf("a pasted key at this core: %d %s", code, out)
	}
	if n := one(`SELECT count(*)::text FROM secret_values WHERE name LIKE $1 || '-%'`, values); n != "0" {
		t.Errorf("%s values of the sign-in are left", n)
	}
	// it is a pasted key now: no service is asked to forget anything, and it is gone for both
	if code, out := call(now, "DELETE", "", nil); code != http.StatusNoContent {
		t.Fatalf("deleted at this core: %d %s", code, out)
	}
	if code, out := call(old, "POST", "/check", nil); code != http.StatusNotFound {
		t.Fatalf("the core before still has it: %d %s", code, out)
	}
	if n := one(`SELECT count(*)::text FROM audit_log WHERE action = 'sign_in.revoked'`); n != "0" {
		t.Errorf("a service was asked %s times", n)
	}
}
