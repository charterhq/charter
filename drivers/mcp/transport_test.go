package mcp_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// FR-007: the key goes only to the origin of its secret; a redirect to another host gets no key and the
// call fails; a transport error names no path, query or header; 401 and 403 are "not sent".
func TestTransport(t *testing.T) {
	const key = "jira-key-0123456789"
	other := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}})
	ctx := tenant.Background()

	// redirect to another host
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Keys: map[string]string{"a": key}, Mode: "redirect=" + other.URL + "/mcp"})
	b := backend(t, jira.URL+"/mcp?token=q-secret", keys(jira.URL, map[string]string{"a": key}))
	_, err := b.List(ctx, "a")
	if err == nil || !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("redirect: %v", err)
	}
	if other.Requests() != 0 {
		t.Fatalf("the other host got %d requests", other.Requests())
	}

	// a key bound to another origin does not go out
	jira.SetMode("ok")
	b = backend(t, jira.URL+"/mcp", keys("https://jira-mcp.example.com", map[string]string{"a": key}))
	if _, err := b.List(ctx, "a"); !errors.Is(err, driver.ErrNotSent) || !strings.Contains(err.Error(), "another origin") {
		t.Fatalf("other origin: %v", err)
	}

	// 401 and 403: not sent, class unauthorized
	for _, mode := range []string{"401", "403"} {
		jira.SetMode(mode)
		b = backend(t, jira.URL+"/mcp", keys(jira.URL, map[string]string{"a": key}))
		_, err := b.Call(driver.AtMostOnce(ctx), "a", "get_issue", json.RawMessage(`{}`))
		var te *mcp.Error
		if !errors.Is(err, driver.ErrNotSent) || !errors.As(err, &te) || !te.Unauthorized() {
			t.Fatalf("%s: %v", mode, err)
		}
	}

	// a transport error tells the operation, the origin and a class, nothing of the request
	b = backend(t, "http://127.0.0.1:1/mcp/path?token=q-secret", keys("http://127.0.0.1:1", map[string]string{"a": key}))
	_, err = b.List(ctx, "a")
	if err == nil {
		t.Fatal("no error")
	}
	if msg := err.Error(); strings.Contains(msg, "/mcp") || strings.Contains(msg, "q-secret") || strings.Contains(msg, key) ||
		!strings.Contains(msg, "http://127.0.0.1:1") {
		t.Fatalf("transport error %q", msg)
	}
}
