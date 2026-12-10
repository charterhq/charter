package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// What is not there answers with one body for every kind of resource: a 404 names nothing.
func TestCanonicalNotFound(t *testing.T) {
	e, _ := setupObjects(t)
	missing := uuid.NewString()
	raw := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	const want = `{"code":"not_found","error":"not found"}` + "\n"
	for _, c := range []struct{ method, path, token, body string }{
		{"GET", "/v1/runs/" + missing, "platform-token", ""},
		{"POST", "/v1/runs/" + missing + "/cancel", "platform-token", `{"reason":"r"}`},
		{"GET", "/v1/objects/" + missing, "platform-token", ""},
		{"GET", "/v1/objects/" + missing + "/files/" + missing, "platform-token", ""},
		{"POST", "/v1/launches/no-such-format?agent=builder&scenario=intake&connection=platform", "alice-token", `{}`},
		{"POST", "/v1/hooks/no-such-agent/platform/requests", "alice-token", `{}`},
		{"POST", "/v1/hooks/builder/platform/no-such-source", "alice-token", `{}`},
		{"POST", "/v1/agents/no-such-agent/scenarios/intake/call?connection=platform", "alice-token", `{}`},
		{"POST", "/v1/conversations/no-such-agent/platform/requests", "alice-token",
			`{"conversation":"c","message_id":"m","author":"a","text":"hi"}`},
		{"GET", "/v1/integrations/access?agent=no-such-agent", "platform-token", ""},
	} {
		code, body := raw(c.method, c.path, c.token, c.body)
		if code != http.StatusNotFound || body != want {
			t.Errorf("%s %s: %d %q, want the canonical 404", c.method, c.path, code, body)
		}
	}
}
