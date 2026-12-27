package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// owned is a client with the key of a person at the address.
func owned(t *testing.T, url string) *mcp.Backend {
	t.Helper()
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: url, Headers: map[string]string{"Authorization": "Bearer key-anna-0123"}, Origin: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// rpc is a server by hand: answer gives the result of a method, or "" for what the protocol does not know.
func rpc(t *testing.T, answer func(w http.ResponseWriter, method string, params json.RawMessage) string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || json.Unmarshal(body, &m) != nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if m.Method == "initialize" {
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"x","version":"1"}}}`, m.ID)
			return
		}
		res := answer(w, m.Method, m.Params)
		if res == "" {
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, m.ID)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, res)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// A list without an end ends here: a cursor that comes back and one that is always new.
func TestEndlessList(t *testing.T) {
	for name, next := range map[string]func(n int32) string{
		"the same cursor": func(int32) string { return "again" },
		"a new cursor":    func(n int32) string { return fmt.Sprint("c", n) },
	} {
		var asked atomic.Int32
		url := rpc(t, func(_ http.ResponseWriter, method string, _ json.RawMessage) string {
			if method != "tools/list" {
				return ""
			}
			n := asked.Add(1)
			return fmt.Sprintf(`{"tools":[{"name":"f%d","inputSchema":{"type":"object"}}],"nextCursor":%q}`, n, next(n))
		})
		_, err := owned(t, url).List(tenant.Background(), "")
		var te *mcp.Error
		if !errors.As(err, &te) || !te.TooBig() || asked.Load() > 50 {
			t.Errorf("%s: %v after %d pages", name, err, asked.Load())
		}
	}
}

// An answer without an end is not read to it, and not asked for again.
func TestHugeAnswer(t *testing.T) {
	var sent, asked atomic.Int64
	url := rpc(t, func(w http.ResponseWriter, method string, _ json.RawMessage) string {
		if method != "tools/call" {
			return ""
		}
		asked.Add(1)
		chunk := []byte(strings.Repeat(" ", 1<<20))
		for range 200 {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				break
			}
		}
		return `{"content":[]}`
	})
	_, err := owned(t, url).Call(tenant.Background(), "", "get_issue", nil)
	var te *mcp.Error
	if !errors.As(err, &te) || !te.TooBig() {
		t.Fatalf("a huge answer: %v", err)
	}
	if asked.Load() != 1 || sent.Load() > 100<<20 {
		t.Fatalf("asked %d times, %d MiB sent", asked.Load(), sent.Load()>>20)
	}
}

// What answers and is no MCP server is told apart from what is down.
func TestNotMCP(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		ctype  string
		body   string
		not    bool
	}{
		"a page":         {200, "text/html", "<html>Sign in</html>", true},
		"another API":    {200, "application/json", `{"ok":true}`, true},
		"no such path":   {404, "text/plain", "not found", true},
		"no such method": {405, "text/plain", "", true},
		"down":           {503, "text/plain", "later", false},
		"broken":         {500, "text/plain", "oops", false},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", tc.ctype)
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		_, err := owned(t, ts.URL).List(tenant.Background(), "")
		var te *mcp.Error
		if !errors.As(err, &te) || te.NotMCP() != tc.not {
			t.Errorf("%s: %v", name, err)
		}
		ts.Close()
	}
}

// 401 refuses the key of a person and may name where to sign in; 403 leaves the key good.
func TestRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		status      int
		www         string
		key, signIn bool
		is, isNot   error
	}{
		"401":         {401, `Bearer realm="x"`, true, false, driver.ErrNotSent, driver.ErrRefused},
		"401 sign in": {401, `Bearer resource_metadata="https://x.example.com/.well-known/oauth-protected-resource"`, true, true, driver.ErrNotSent, driver.ErrRefused},
		"403":         {403, "", false, false, driver.ErrRefused, driver.ErrNotSent},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.www != "" {
				w.Header().Set("WWW-Authenticate", tc.www)
			}
			w.WriteHeader(tc.status)
		}))
		_, err := owned(t, ts.URL).List(tenant.Background(), "")
		var te *mcp.Error
		if !errors.As(err, &te) || te.Unauthorized() != tc.key || te.SignIn() != tc.signIn || !errors.Is(err, tc.is) || errors.Is(err, tc.isNot) {
			t.Errorf("%s: %v", name, err)
		}
		ts.Close()
	}
}

// A server that started again does not know the session: the client opens another one, 404 is no other kind of server.
func TestServerStartedAgain(t *testing.T) {
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}})
	b := owned(t, srv.URL)
	if _, err := b.List(tenant.Background(), ""); err != nil {
		t.Fatal(err)
	}
	srv.SetFunctions([]string{"get_issue", "search"}, nil)
	if defs, err := b.List(tenant.Background(), ""); err != nil || len(defs) != 2 {
		t.Fatalf("after a restart: %d functions, %v", len(defs), err)
	}
}

// A server may say to keep its list: before a change the core asks for the list of now.
func TestFreshList(t *testing.T) {
	srv := sdk.NewServer(&sdk.Implementation{Name: "x"}, &sdk.ServerOptions{
		SetCacheable: func(_ context.Context, _ sdk.Request, c *sdk.Cacheable) { c.TTLMs = 3600_000 },
	})
	add := func(name string) {
		sdk.AddTool(srv, &sdk.Tool{Name: name}, func(context.Context, *sdk.CallToolRequest, map[string]any) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{}, nil, nil
		})
	}
	add("one")
	ts := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{Stateless: true}))
	defer ts.Close()
	b := owned(t, ts.URL)
	if defs, err := b.List(tenant.Background(), ""); err != nil || len(defs) != 1 {
		t.Fatalf("%d %v", len(defs), err)
	}
	add("two")
	kept, err := b.List(tenant.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 {
		t.Log("the client kept no list: the server spoke an earlier protocol")
	}
	if defs, err := b.List(driver.Fresh(tenant.Background()), ""); err != nil || len(defs) != 2 {
		t.Fatalf("a fresh list has %d functions, %v", len(defs), err)
	}
}
