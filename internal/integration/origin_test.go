package integration_test

import (
	"testing"

	"github.com/charterhq/charter/internal/integration"
)

func TestOrigin(t *testing.T) {
	same := []string{"https://x.example.com", "https://x.example.com:443", "HTTPS://X.Example.com./mcp", "https://x.example.com:443/mcp?q=1"}
	for _, raw := range same {
		got, err := integration.Origin(raw)
		if err != nil || got != "https://x.example.com:443" {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for raw, want := range map[string]string{"http://localhost:8701/mcp": "http://localhost:8701", "http://127.0.0.1": "http://127.0.0.1:80",
		"https://[::1]:8443": "https://[::1]:8443"} {
		if got, err := integration.Origin(raw); err != nil || got != want {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for _, bad := range []string{"http://example.com", "ftp://x", "https://user:pw@x.example.com", "x.example.com", ""} {
		if got, err := integration.Origin(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
	if _, err := integration.OriginOnly("https://x.example.com/mcp"); err == nil {
		t.Error("an origin with a path accepted")
	}
	if got, err := integration.OriginOnly("https://x.example.com/"); err != nil || got != "https://x.example.com:443" {
		t.Errorf("trailing slash: %q %v", got, err)
	}
}
