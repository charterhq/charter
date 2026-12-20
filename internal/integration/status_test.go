package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// kvVault is a KV v2 mount "secret" with a root token (no time to live), or 500 when it fails.
type kvVault struct {
	mu     sync.Mutex
	data   map[string]string // path under the mount -> the value of key "token"
	failed bool
}

func (v *kvVault) fail(on bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.failed = on
}

func (v *kvVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.failed {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	switch {
	case r.URL.Path == "/v1/auth/token/lookup-self":
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ttl": 0, "renewable": false}})
		return
	case strings.HasPrefix(r.URL.Path, "/v1/secret/metadata/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": []string{"mcp/"}}})
		return
	}
	p, ok := strings.CutPrefix(r.URL.Path, "/v1/secret/data/")
	if !ok || v.data[p] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"token": v.data[p]}}})
}

// Vault fails: the last value holds, and the status of the secret says error in integration_status
// and in what /v1/secrets and /v1/integrations/servers answer – a literal reference and a template.
func TestChecksVaultFails(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	vault := &kvVault{data: map[string]string{
		"charter/mcp/jira":                 "jira-token-0123456789",
		"charter/mcp/agents/ticket-triage": "agent-key-0123456789",
	}}
	vsrv := httptest.NewServer(vault)
	t.Cleanup(vsrv.Close)
	keys := map[string]string{"s": "jira-token-0123456789", "ticket-triage": "agent-key-0123456789"}
	jira := testmcp.Start(t, testmcp.Config{Name: "jira", Read: []string{"get_issue"}, Keys: map[string]string{"s": keys["s"]}})
	gw := testmcp.Start(t, testmcp.Config{Name: "gw", Read: []string{"search"}, Keys: map[string]string{"ticket-triage": keys["ticket-triage"]}})
	publish(t, pool, "ticket-triage", map[string]any{"triage": map[string]any{"tools": []string{"jira.get_issue", "grafana.search"}}})
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "vault:mcp/jira#token", origin: "` + jira.URL + `"}
  - {name: agent-key, ref: "vault:mcp/agents/{agent}#token", origin: "` + gw.URL + `"}
mcp_servers:
  - {name: jira, url: "` + jira.URL + `/mcp", refs: [jira], auth: {type: header, scheme: Bearer, secret: jira-token}, read: {jira: [get_issue]}}
  - {name: gw, url: "` + gw.URL + `/mcp", refs: [grafana], auth: {type: agent_header, scheme: Bearer, secret: agent-key}, read: {grafana: [search]}}
`
	st, err := secret.NewStore(secret.StoreConfig{Vault: &secret.VaultConfig{Addr: vsrv.URL, Mount: "secret", Prefix: "charter", Token: "root-token-0123456789"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := integration.Apply(ctx, pool, []byte(file), platform, integration.Options{}, integration.Env{Store: st, Check: checker}); err != nil {
		t.Fatal(err)
	}
	live, err := integration.NewLive(ctx, pool, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &integration.Checks{Live: live, Store: st, Pool: pool, Check: checker, Replica: "r1"}
	statuses := func() map[string]string {
		t.Helper()
		if err := c.Once(ctx); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		rows, err := pool.Query(ctx, `SELECT name, status FROM integration_status WHERE kind = 'secret' AND replica = 'r1'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name, status string
			if err := rows.Scan(&name, &status); err != nil {
				t.Fatal(err)
			}
			out["table "+name] = status
		}
		list, err := integration.Secrets(ctx, pool, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range list {
			out["secrets "+s.Name] = s.Status
		}
		servers, err := integration.Servers(ctx, pool, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, srv := range servers.Servers {
			for _, s := range srv.Secrets {
				out["servers "+srv.Name+" "+s.Name] = s.Status
			}
		}
		return out
	}
	want := func(got map[string]string, status string) {
		t.Helper()
		for _, k := range []string{"table jira-token", "table agent-key", "secrets jira-token", "secrets agent-key", "servers jira jira-token", "servers gw agent-key"} {
			if got[k] != status {
				t.Fatalf("%s: %q, want %q (all %v)", k, got[k], status, got)
			}
		}
	}
	want(statuses(), secret.StatusOK)

	vault.fail(true)
	st.Refresh(ctx, nil) // the template is read again by the refresh, not by the check
	want(statuses(), secret.StatusError)
	// the last value holds while Vault fails
	if v, err := st.Value(ctx, mustVault(t, "vault:mcp/jira#token")); err != nil || v != "jira-token-0123456789" {
		t.Fatalf("the last value: %q %v", v, err)
	}
	snap := live.Snapshot()
	var gwSrv *integration.Server
	for _, s := range snap.Servers {
		if s.Name == "gw" {
			gwSrv = s
		}
	}
	if k, err := snap.KeyOf(ctx, st, gwSrv, "ticket-triage"); err != nil || !strings.HasSuffix(k.Value, "agent-key-0123456789") {
		t.Fatalf("the last key of the agent: %+v %v", k, err)
	}

	vault.fail(false)
	st.Refresh(ctx, nil)
	want(statuses(), secret.StatusOK)
}

func mustVault(t *testing.T, s string) secret.Ref {
	t.Helper()
	r, err := secret.ParseRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
