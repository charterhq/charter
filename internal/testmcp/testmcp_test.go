package testmcp_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

type keyed struct {
	key  string
	base http.RoundTripper
}

func (k keyed) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+k.key)
	return k.base.RoundTrip(r)
}

func connect(t *testing.T, url, key string) *sdk.ClientSession {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "t"}, nil)
	cs, err := c.Connect(tenant.Background(), &sdk.StreamableClientTransport{Endpoint: url,
		HTTPClient: &http.Client{Transport: keyed{key: key, base: http.DefaultTransport}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestGatewayKeysCalls(t *testing.T) {
	s := testmcp.Start(t, testmcp.Config{Name: "gw", Read: []string{"search"}, Mutating: []string{"create_issue"},
		Keys: map[string]string{"triage": "k-triage-0123"}, Gateway: true, Refs: []string{"jira", "grafana"},
		Errors: map[string]string{"search": "boom"}})
	ctx := tenant.Background()
	cs := connect(t, s.URL, "k-triage-0123")
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "grafana-create_issue,grafana-search,jira-create_issue,jira-search" {
		t.Fatalf("names %v", names)
	}
	out, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "jira-create_issue", Arguments: map[string]any{"x": 1}})
	if err != nil || out.IsError {
		t.Fatalf("call %v %v", out, err)
	}
	if out, _ := cs.CallTool(ctx, &sdk.CallToolParams{Name: "jira-search"}); !out.IsError {
		t.Fatal("tool error expected")
	}
	var we *jsonrpc.Error
	if _, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "nope"}); !errors.As(err, &we) {
		t.Fatalf("unknown tool must be a JSON-RPC error: %v", err)
	}
	if s.Count("jira-create_issue") != 1 || s.Count("jira-search") != 1 {
		t.Fatalf("calls %v", s.Calls())
	}
	resp, err := http.Get(s.URL + "/calls")
	if err != nil {
		t.Fatal(err)
	}
	var calls map[string]int
	_ = json.NewDecoder(resp.Body).Decode(&calls)
	_ = resp.Body.Close()
	if calls["jira-create_issue"] != 1 {
		t.Fatalf("GET /calls %v", calls)
	}
	if a := s.Agents(); len(a) == 0 || a[0] != "triage" {
		t.Fatalf("agents %v", a)
	}

	c := sdk.NewClient(&sdk.Implementation{Name: "t"}, nil)
	if _, err := c.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: s.URL,
		HTTPClient: &http.Client{Transport: keyed{key: "wrong", base: http.DefaultTransport}}}, nil); err == nil {
		t.Fatal("a wrong key must not connect")
	}
}

func TestEchoKeyAndModes(t *testing.T) {
	s := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue"}, Mode: "echo-key"})
	cs := connect(t, s.URL, "secret-key-0123456789")
	res, err := cs.ListTools(tenant.Background(), nil)
	if err != nil || !strings.Contains(res.Tools[0].Description, "secret-key-0123456789") {
		t.Fatalf("description %v %v", res, err)
	}
	if res.Tools[0].Name != "get_issue" {
		t.Fatalf("one ref without gateway keeps the name: %s", res.Tools[0].Name)
	}
	s.SetMode("off")
	if _, err := cs.ListTools(tenant.Background(), nil); err == nil {
		t.Fatal("off must fail")
	}
}
