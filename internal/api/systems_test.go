package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/tenant"
)

// Everyone of an organization sees the systems open to it, with what the form of a connection asks; where the
// server of a system is and the headers of a key are never told, and neither is a system of others.
func TestSystemsList(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"Hello"}`)
	sys := tenant.System(tenant.Background(), tenant.Installation)
	if _, err := e.pool.Exec(sys, `INSERT INTO organizations (id, name, slug) VALUES ($1, 'other', 'other')`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	spec := `{"name":"NAME","title":"Tracker","url":"http://mcp-tracker:8000/mcp","origin":"http://mcp-tracker:8000","addresses":["https://tracker.example.com"],
		"auth":{"hint":"Profile, tokens","fields":[{"name":"key","secret":true}],"headers":[{"name":"X-Tracker-Token","value":"{key}"}]},
		"functions":{"get_issue":{"title":"Read an issue","effect":"read"}}}`
	for name, org := range map[string]string{"tracker": "default", "secret-lab": "other"} {
		if _, err := e.pool.Exec(sys, `INSERT INTO integration_systems (name, owner, spec, orgs, updated_by) VALUES ($1, 'file', $2, $3, 'test')`,
			name, strings.Replace(spec, "NAME", name, 1), []string{org}); err != nil {
			t.Fatal(err)
		}
	}
	for _, who := range []string{"bob-token", "platform-token"} {
		code, out := call(t, e, "GET", "/v1/systems", who, nil)
		body := jsonOf(out)
		if code != http.StatusOK || !strings.Contains(body, `"https://tracker.example.com"`) ||
			!strings.Contains(body, `"hint":"Profile, tokens"`) || !strings.Contains(body, `"name":"get_issue"`) {
			t.Fatalf("as %s: %d %s", who, code, body)
		}
		for _, never := range []string{"secret-lab", "mcp-tracker", "X-Tracker-Token"} {
			if strings.Contains(body, never) {
				t.Errorf("as %s the list shows %s: %s", who, never, body)
			}
		}
	}
	if code, _ := call(t, e, "GET", "/v1/systems", "wrong-token", nil); code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", code)
	}
}
