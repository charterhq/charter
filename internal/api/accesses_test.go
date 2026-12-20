package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const crmKey = "crm-key-canary-0123456789"

var crmIntegration = pkg.Integration{Name: "crm", Title: "Fake CRM", Host: "https://api.crm.example",
	Auth:  pkg.IntegrationAuth{Type: "header", Header: "Authorization", Scheme: "Bearer"},
	Check: "/api/v2/me", Hint: "Settings, API keys. Help: https://evil.example/steal and https://crm.example.com/help",
	Operations: []pkg.IntegrationOperation{{ID: "deals", Kind: "read", Prefix: "/api/v2/deals", Label: "read deals"},
		{ID: "me", Kind: "read", Prefix: "/api/v2/me", Label: "who the key is"}}}

// accessEnv is an installation where alice owns agent deals whose version reads crm; the system is a
// test server at 127.0.0.1, which the policy of the installation lets in as a private network.
func accessEnv(t *testing.T, ownersEnabled bool) (env, *api.Server, string) {
	t.Helper()
	pool := testdb.New(t)
	ctx := tenant.Background()
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	bob := testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	stored := map[string]any{"agent": pkg.Agent{Spec: pkg.AgentSpec{Integrations: []pkg.Integration{crmIntegration}}},
		"scenarios": map[string]any{}, "connections": map[string]any{"support": map[string]any{"name": "support"}}}
	b, _ := json.Marshal(stored)
	if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "deals", Team: "t", OwnerID: alice}, "1.0.0", "sha", b); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+crmKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"id":"u1"}`))
	}))
	t.Cleanup(upstream.Close)
	port := upstream.URL[strings.LastIndex(upstream.URL, ":")+1:]
	owners := ""
	if ownersEnabled {
		owners = "owners: {enabled: true, allow_http: true, private_networks: [127.0.0.0/8, \"::1/128\"], ports: [" + port + "], hosts: {deny: [blocked.example]}}\n"
	}
	file := "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: prod}\n" + owners
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	values, err := secret.NewValues(pool, bytes.Repeat([]byte{7}, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, _ := secret.NewStore(secret.StoreConfig{Values: values, Masker: secret.NewSet(nil)})
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	s := &api.Server{Pool: pool, Tokens: map[string]string{"cli-token": "lead"}, Platform: map[string]bool{"lead": true}, Values: values, Log: slog.Default(),
		Live: live, Accesses: &accesses.Service{Pool: pool, Values: values, Live: live.Snapshot, Sync: live.Sync},
		OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(srv.Close)
	people := map[string]string{"alice": testdb.Session(t, pool, alice), "bob": testdb.Session(t, pool, bob)}
	return env{srv: srv, pool: pool, s: s, people: people}, s, "http://localhost:" + port
}

func rawCall(t *testing.T, e env, method, path, token string, body any) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	authorize(e, req, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func TestAccesses(t *testing.T) {
	e, s, system := accessEnv(t, true)
	ctx := tenant.Background()
	digest := pkg.OpsDigest(crmIntegration)
	sync := func() {
		if err := s.Live.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	list := func(token string) []map[string]any {
		code, body := rawCall(t, e, "GET", "/v1/agents/deals/integrations", token, nil)
		if code != 200 {
			t.Fatalf("list as %s: %d %s", token, code, body)
		}
		var items []map[string]any
		_ = json.Unmarshal([]byte(body), &items)
		return items
	}
	// before an access: the rights come from the operations, the hint keeps no link
	items := list("alice")
	if len(items) != 1 || items[0]["state"] != "no_access" || items[0]["ops_digest"] != digest {
		t.Fatalf("items: %v", items)
	}
	if h := items[0]["hint"].(string); strings.Contains(h, "evil.example") || strings.Contains(h, "crm.example.com") {
		t.Fatalf("a link in the hint before the address: %s", h)
	}
	if r := items[0]["rights"].([]any)[0].(map[string]any); !strings.Contains(r["text"].(string), "/api/v2/deals and everything under it") {
		t.Fatalf("rights: %v", r)
	}
	// someone else does not see the agent
	if code, _ := rawCall(t, e, "GET", "/v1/agents/deals/integrations", "bob", nil); code != http.StatusNotFound {
		t.Fatalf("bob lists: %d", code)
	}
	good := map[string]any{"url": system + "/app/deals", "fields": map[string]string{"key": crmKey}, "ops_digest": digest}
	if code, _ := rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "bob", good); code != http.StatusNotFound {
		t.Fatalf("bob enters: %d", code)
	}
	for _, tc := range []struct {
		body       map[string]any
		code       int
		errCode    string
		path, desc string
	}{
		{map[string]any{"url": "ftp://x.example", "fields": map[string]string{"key": crmKey}, "ops_digest": digest}, 422, "invalid_url", "", "scheme"},
		{map[string]any{"url": "https://127.0.0.1/", "fields": map[string]string{"key": crmKey}, "ops_digest": digest}, 422, "invalid_url", "", "literal"},
		{map[string]any{"url": "https://crm.blocked.example/", "fields": map[string]string{"key": crmKey}, "ops_digest": digest}, 403, "policy_host", "", "denied host"},
		{map[string]any{"url": system, "fields": map[string]string{"key": "short"}, "ops_digest": digest}, 422, "too_short", "", "short"},
		{map[string]any{"url": system, "fields": map[string]string{"key": crmKey, "x": "y"}, "ops_digest": digest}, 422, "fields", "", "extra field"},
		{map[string]any{"url": system, "fields": map[string]string{"key": crmKey}, "ops_digest": "sha256:old"}, 409, "stale", "", "stale"},
		{good, 404, "integration_unknown", "/v1/accesses/deals/erp", "unknown integration"},
	} {
		path := tc.path
		if path == "" {
			path = "/v1/accesses/deals/crm"
		}
		code, body := rawCall(t, e, "PUT", path, "alice", tc.body)
		if code != tc.code || !strings.Contains(body, `"`+tc.errCode+`"`) || strings.Contains(body, crmKey) {
			t.Errorf("%s: %d %s", tc.desc, code, body)
		}
	}
	// a wrong key is kept as refused, with the reason
	wrong := map[string]any{"url": system, "fields": map[string]string{"key": "wrong-key-0123456789"}, "ops_digest": digest}
	code, body := rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "alice", wrong)
	if code != 200 || !strings.Contains(body, `"state":"refused"`) || !strings.Contains(body, "status_401") {
		t.Fatalf("wrong key: %d %s", code, body)
	}
	code, body = rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "alice", good)
	if code != 200 || !strings.Contains(body, `"state":"ok"`) || strings.Contains(body, crmKey) {
		t.Fatalf("enter: %d %s", code, body)
	}
	sync()
	items = list("alice")
	if items[0]["state"] != "ok" || items[0]["origin"] != system {
		t.Fatalf("after the access: %v", items[0])
	}
	if raw, _ := json.Marshal(items); bytes.Contains(raw, []byte(crmKey)) {
		t.Fatal("the key in the list")
	}
	// the key is a db value under the name of the access, and the API of secrets does not touch it
	var name string
	if err := e.pool.QueryRow(ctx, `SELECT name FROM secret_values WHERE name LIKE 'acc-%'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if code, body := rawCall(t, e, "PUT", "/v1/secrets/"+name+"/value", "cli-token", map[string]string{"value": "x-0123456789"}); code != 422 {
		t.Fatalf("secrets API over an access key: %d %s", code, body)
	}
	if code, _ := rawCall(t, e, "POST", "/v1/accesses/deals/crm/check", "alice", nil); code != 200 {
		t.Fatalf("check: %d", code)
	}
	// the platform enters for the owner too; the access stays the owner's
	if code, body := rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "cli-token", good); code != 200 {
		t.Fatalf("platform: %d %s", code, body)
	}
	sync()
	if a := s.Live.Snapshot().IntegrationAccessOf(access.DefaultAgent("deals"), "crm"); a == nil {
		t.Fatal("no access in the snapshot")
	}
	// the owner takes the access away and enters it again; each change and the check are in the log
	if code, body := rawCall(t, e, "DELETE", "/v1/accesses/deals/crm", "alice", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, body := rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "alice", good); code != 200 {
		t.Fatalf("again: %d %s", code, body)
	}
	var set, checked, revoked int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action = 'access.set'), count(*) FILTER (WHERE action = 'access.checked'),
		count(*) FILTER (WHERE action = 'access.revoked') FROM audit_log WHERE target = 'integration:deals/crm'`).Scan(&set, &checked, &revoked)
	if set < 3 || checked < 1 || revoked != 1 {
		t.Fatalf("the log of the access: set %d, checked %d, revoked %d", set, checked, revoked)
	}
	// a transfer takes the accesses away with their keys
	var bob string
	_ = e.pool.QueryRow(ctx, `SELECT id::text FROM accounts WHERE username = 'bob'`).Scan(&bob)
	st := &registry.Store{Pool: e.pool}
	if err := st.Transfer(ctx, "deals", uuid.MustParse(bob), audit.Actor{Name: "pat"}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM integration_accesses) + (SELECT count(*) FROM secret_values WHERE name LIKE 'acc-%')`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows after a transfer", n)
	}
}

// The installation decides: without the section owners nobody enters an access.
func TestAccessesOff(t *testing.T) {
	e, _, system := accessEnv(t, false)
	body := map[string]any{"url": system, "fields": map[string]string{"key": crmKey}, "ops_digest": pkg.OpsDigest(crmIntegration)}
	if code, out := rawCall(t, e, "PUT", "/v1/accesses/deals/crm", "alice", body); code != http.StatusForbidden || !strings.Contains(out, "policy_off") {
		t.Fatalf("off: %d %s", code, out)
	}
}
