package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
)

const registryFile = `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
mcp_servers:
  - {name: jira, url: "https://jira-mcp.example.com/mcp", refs: [jira], auth: {type: none}, read: {jira: [get_issue]}}
`

// Story 5.6: the platform and a token of CHARTER_REGISTRY_APPLIERS apply; a publisher token and a person
// who has the name of the token do not.
func TestApplyIntegrationsRights(t *testing.T) {
	base, s := setupObjects(t)
	store, _ := secret.NewStore(secret.StoreConfig{})
	s.Tokens["ci-install-token-0001"] = "ci-installation"
	s.Tokens["publisher-token-0001"] = "gitlab-ci"
	s.Publishers = map[string]bool{"gitlab-ci": true}
	s.Appliers = map[string]bool{"ci-installation": true}
	s.Integrations = integration.Env{Store: store}
	post := func(token, query, body string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, base.srv.URL+"/v1/integrations/apply"+query, bytes.NewReader([]byte(body)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/yaml")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	if code, out := post("platform-token", "?dry_run=true", registryFile); code != http.StatusOK || out["applied"] != false {
		t.Fatalf("platform dry run: %d %v", code, out)
	}
	code, out := post("platform-token", "", registryFile)
	if code != http.StatusOK || out["applied"] != true || out["base_revision"] != "none" {
		t.Fatalf("platform: %d %v", code, out)
	}
	if code, out := post("ci-install-token-0001", "?expect="+out["revision"].(string), registryFile); code != http.StatusOK || out["unchanged"] != true {
		t.Fatalf("CI token: %d %v", code, out)
	}
	if code, out := post("publisher-token-0001", "", registryFile); code != http.StatusForbidden || out["code"] != "forbidden" {
		t.Fatalf("publisher: %d %v", code, out)
	}
	if code, out := post("alice-token", "", registryFile); code != http.StatusForbidden {
		t.Fatalf("a token outside both lists: %d %v", code, out)
	}
	if code, out := post("platform-token", "", registryFile+"channels: []\n"); code != http.StatusUnprocessableEntity || out["code"] != "unsupported" {
		t.Fatalf("future key: %d %v", code, out)
	}
	big := registryFile + "#" + string(bytes.Repeat([]byte("x"), integration.MaxFileBytes))
	if code, _ := post("platform-token", "", big); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d", code)
	}
	p := newIDP(t)
	e := withOIDC(t, base, p)
	// the core refuses a person named like a token at login already; whatever the path, no apply
	if code, _ := login(t, e, p, "ci-installation", "/").do(t, "POST", "/v1/integrations/apply", map[string]string{}, false); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("a person with the name of the token: %d", code)
	}
	// the status of the tools port follows the registry without a restart: setupObjects runs on stubs,
	// the check of the status itself is in TestStatus
}
