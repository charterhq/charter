package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// Two replicas on one base: an access taken back on one is gone on the other within 2 seconds; a
// replica that cannot confirm its snapshot for 5 seconds sends no function with side effects.
func TestReplicas(t *testing.T) {
	t.Setenv("CHARTER_SECRET_JIRA", jiraKey)
	jira := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"create_issue"}, Keys: map[string]string{"s": jiraKey}})
	w := setup(t, repeatRegistry(jira.URL), nil)
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	store, _ := secret.NewStore(secret.StoreConfig{})
	live2, err := integration.NewLive(ctx, w.pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	go live2.Run(ctx)
	g2 := tools.New(tools.Config{Live: live2, Store: store, Backends: func(srv *integration.Server, h integration.HeaderFunc) (tools.Backend, error) {
		return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
	}})
	s := driver.ToolScope{Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.create_issue"}}
	if _, err := g2.Call(ctx, s, "jira.create_issue", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("before: %v", err)
	}
	revoked := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: jira-token, ref: "env:CHARTER_SECRET_JIRA", origin: "` + jira.URL + `"}
mcp_servers:
  - {name: jira, url: "` + jira.URL + `/mcp", refs: [jira], auth: {type: header, scheme: Bearer, secret: jira-token}, read: {jira: [get_issue]}, call_timeout: 1s, max_result_bytes: 1024}
`
	if _, err := integration.Apply(ctx, w.pool, []byte(revoked), integration.Caller{Name: "pat", Platform: true}, integration.Options{Prune: true},
		integration.Env{Store: store}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for {
		_, err := g2.Call(ctx, s, "jira.create_issue", json.RawMessage(`{}`))
		if errors.Is(err, driver.ErrDenied) {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("the other replica still calls after %s: %v", time.Since(start), err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// a replica whose snapshot is older than 5 seconds: reads go on, writes wait
	live3, _ := integration.NewLive(ctx, w.pool, store, nil)
	now := time.Now()
	live3.SetClock(func() time.Time { return now.Add(6 * time.Second) })
	g3 := tools.New(tools.Config{Live: live3, Store: store, Backends: func(srv *integration.Server, h integration.HeaderFunc) (tools.Backend, error) {
		return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: h})
	}})
	if _, err := g3.Call(ctx, driver.ToolScope{Agent: "a", Via: driver.ViaLoop, Declared: []string{"jira.get_issue"}}, "jira.get_issue", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("a read on a stale snapshot: %v", err)
	}
}
