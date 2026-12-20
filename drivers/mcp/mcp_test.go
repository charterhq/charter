package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// keys gives every agent its key of the fake server, bound to the origin of the server.
func keys(url string, byAgent map[string]string) func(context.Context, string) (string, string, string, error) {
	return func(_ context.Context, agent string) (string, string, string, error) {
		k, ok := byAgent[agent]
		if !ok {
			k = byAgent["*"]
		}
		return "Authorization", "Bearer " + k, url, nil
	}
}

func backend(t *testing.T, url string, header func(context.Context, string) (string, string, string, error)) *mcp.Backend {
	t.Helper()
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: url, Header: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestListAndCall(t *testing.T) {
	gw := testmcp.Start(t, testmcp.Config{Name: "gw", Read: []string{"search", "get_issue"}, Gateway: true, Refs: []string{"jira"},
		Keys: map[string]string{"triage": "k-triage", "default": "k-default"}, Errors: map[string]string{"get_issue": "issue not found"}})
	b := backend(t, gw.URL, keys(gw.URL, map[string]string{"triage": "k-triage", "*": "k-default"}))
	ctx := tenant.Background()

	defs, err := b.List(ctx, "triage")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "jira-get_issue,jira-search" || defs[1].Description != "search of gw" || !defs[1].ReadOnlyHint {
		t.Fatalf("defs %+v", defs)
	}
	out, err := b.Call(ctx, "triage", "jira-search", json.RawMessage(`{"jql":"project = SRE"}`))
	if err != nil || !strings.Contains(string(out), "project = SRE") {
		t.Fatalf("call %s %v", out, err)
	}
	if _, err = b.Call(ctx, "other", "jira-search", nil); err != nil {
		t.Fatalf("fallback key %v", err)
	}
	var te *mcp.ToolError
	if _, err := b.Call(ctx, "triage", "jira-get_issue", json.RawMessage(`{}`)); !errors.As(err, &te) || !strings.Contains(te.Text, "issue not found") {
		t.Fatalf("tool error %v", err)
	}
	// a JSON-RPC error of the server (unknown tool) is a tool error: the server answered and did nothing
	if _, err := b.Call(driver.AtMostOnce(ctx), "triage", "jira-nope", json.RawMessage(`{}`)); !errors.As(err, &te) || !strings.Contains(te.Text, "unknown tool") {
		t.Fatalf("unknown tool %v", err)
	}
	seen := map[string]bool{}
	for _, a := range gw.Agents() {
		seen[a] = true
	}
	if !seen["triage"] || !seen["default"] || len(seen) != 2 {
		t.Fatalf("keys %v", seen)
	}
}

// Live server: CHARTER_TEST_MCP_URL, CHARTER_TEST_MCP_KEY, CHARTER_TEST_MCP_LIVE_TOOL (its name on the
// server, called without arguments).
func TestLive(t *testing.T) {
	url, key, tool := os.Getenv("CHARTER_TEST_MCP_URL"), os.Getenv("CHARTER_TEST_MCP_KEY"), os.Getenv("CHARTER_TEST_MCP_LIVE_TOOL")
	if url == "" || key == "" || tool == "" {
		t.Skip("live server is not configured")
	}
	b := backend(t, url, keys(url, map[string]string{"*": key}))
	defs, err := b.List(tenant.Background(), "live")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d functions", len(defs))
	out, err := b.Call(tenant.Background(), "live", tool, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %.300s", tool, out)
}

func TestAtMostOnceNotSent(t *testing.T) {
	b := backend(t, "http://127.0.0.1:1/mcp", keys("http://127.0.0.1:1", map[string]string{"*": "k-0123456789"}))
	_, err := b.Call(driver.AtMostOnce(tenant.Background()), "a", "jira-create", json.RawMessage(`{}`))
	if !errors.Is(err, driver.ErrNotSent) {
		t.Fatalf("unreachable server is not reported as not sent: %v", err)
	}
}

// The function runs, then the connection drops before the answer: the outcome is unknown, not "not
// sent", and the function is not called again.
func TestAtMostOnceLostAnswer(t *testing.T) {
	gw := testmcp.Start(t, testmcp.Config{Mutating: []string{"create"}, Gateway: true, Refs: []string{"jira"}, Mode: "drop-after-call"})
	b := backend(t, gw.URL, keys(gw.URL, map[string]string{"*": "k-0123456789"}))
	_, err := b.Call(driver.AtMostOnce(tenant.Background()), "a", "jira-create", json.RawMessage(`{}`))
	var te *mcp.ToolError
	if err == nil || errors.Is(err, driver.ErrNotSent) || errors.As(err, &te) {
		t.Fatalf("lost answer must be an unknown outcome: %v", err)
	}
	if n := gw.Count("jira-create"); n != 1 {
		t.Fatalf("function ran %d times", n)
	}
}
