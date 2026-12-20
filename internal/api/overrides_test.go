package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

type sender func(token, method, path string, body []byte) (int, map[string]any)

// overrideServer is a server of the open build over pool with its own organizations in memory, as a
// replica holds them; its organizations sync once a second until the test ends.
func overrideServer(t *testing.T, s *api.Server) sender {
	t.Helper()
	ctx, cancel := context.WithCancel(tenant.Background())
	t.Cleanup(cancel)
	orgs, err := entitlement.NewOrgs(ctx, s.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	go orgs.Run(ctx)
	s.Points = entitlement.NewPoints(entitlement.OSS{}, nil).WithOrgs(orgs)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return func(token, method, path string, body []byte) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
}

func entitlementOf(t *testing.T, send sender, token, name string) map[string]any {
	t.Helper()
	code, out := send(token, "GET", "/v1/entitlements", nil)
	if code != http.StatusOK {
		t.Fatalf("entitlements: %d %v", code, out)
	}
	for _, it := range out["entitlements"].([]any) {
		if m := it.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no %s", name)
	return nil
}

// T067 and T069 of spec 021: admin_only on agents.create – an owner's token is refused with source
// admin, the platform publishes; removing the override brings back what was. A second replica on the
// same database sees the change within a second.
func TestOverrideAdminOnly(t *testing.T) {
	pool := testdb.New(t)
	jane := testdb.Account(t, pool, "https://idp.example.com", "jane-sub", "jane.doe")
	tokens := map[string]string{"ops-token": "ops", "jane-ci-token": "jane-ci"}
	send := overrideServer(t, &api.Server{Pool: pool, Tokens: tokens, Platform: map[string]bool{"ops": true}, Log: slog.Default()})
	other := overrideServer(t, &api.Server{Pool: pool, Tokens: tokens, Platform: map[string]bool{"ops": true}, Log: slog.Default()})
	b, _ := json.Marshal(map[string]any{"account": jane.String()})
	if code, out := send("ops-token", "PUT", "/v1/tokens/jane-ci/owner", b); code != http.StatusOK {
		t.Fatalf("bind: %d %v", code, out)
	}
	archive, err := pkg.Pack(copyExample(t))
	if err != nil {
		t.Fatal(err)
	}

	// what the platform only may do is not for others to set
	if code, _ := send("jane-ci-token", "PUT", "/v1/entitlements/overrides/agents.create", []byte(`{"admin_only": true}`)); code != http.StatusForbidden {
		t.Fatalf("an owner sets an override: %d", code)
	}
	for body, want := range map[string]string{
		`{"limits": [{"limit": 1, "period": "day", "per": "org"}]}`: "invalid_override", // a period on a gauge
		`{"limits": [{"limit": 1, "per": "agent"}]}`:                "invalid_override", // agents are counted per org
	} {
		if code, out := send("ops-token", "PUT", "/v1/entitlements/overrides/agents.create", []byte(body)); code != http.StatusUnprocessableEntity || out["code"] != want {
			t.Fatalf("%s: %d %v", body, code, out)
		}
	}
	if code, out := send("ops-token", "PUT", "/v1/entitlements/overrides/no.such", []byte(`{}`)); code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("an unknown name: %d %v", code, out)
	}

	start := time.Now()
	code, out := send("ops-token", "PUT", "/v1/entitlements/overrides/agents.create", []byte(`{"admin_only": true}`))
	if code != http.StatusOK || out["enabled"] != true || out["admin_only"] != true || out["name"] != "agents.create" {
		t.Fatalf("put: %d %v", code, out)
	}
	// the other replica learns it from its poll, within a second (and a margin for a slow machine)
	for {
		if m := entitlementOf(t, other, "jane-ci-token", "agents.create"); m["reason"] == "admin_only" && m["source"] == "admin" {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("the second replica did not see the override in %s", time.Since(start))
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("the second replica saw the override in %s", time.Since(start).Round(time.Millisecond))

	code, out = send("jane-ci-token", "POST", "/v1/packages", archive)
	if code != http.StatusForbidden || out["code"] != "entitlement_denied" || out["entitlement"] != "agents.create" ||
		out["reason"] != "admin_only" || out["source"] != "admin" {
		t.Fatalf("an owner creates an agent under admin_only: %d %v", code, out)
	}
	if code, out := send("ops-token", "POST", "/v1/packages?owner="+jane.String(), archive); code != http.StatusOK || out["new"] != true {
		t.Fatalf("the platform creates an agent under admin_only: %d %v", code, out)
	}
	code, out = send("ops-token", "GET", "/v1/entitlements/overrides", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}

	if code, _ := send("ops-token", "DELETE", "/v1/entitlements/overrides/agents.create", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if m := entitlementOf(t, send, "jane-ci-token", "agents.create"); m["allowed"] != true {
		t.Fatalf("the override removed: %v", m)
	}
}
