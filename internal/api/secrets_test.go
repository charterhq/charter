package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

const dbRegistry = `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: prod}
secrets:
  - {name: jira-token, ref: "db:jira-token", origin: "https://jira-mcp.example.com"}
mcp_servers:
  - {name: jira, url: "https://jira-mcp.example.com/mcp", refs: [jira], auth: {type: header, secret: jira-token}, read: {jira: [get_issue]}}
`

// Story 3.1 and FR-006: a db value is written through the API and read by another replica within 2
// seconds; the API tells metadata, never the value; outside the platform team every route is 403; a
// body that cannot be read is answered and logged with a fixed text.
func TestSecretValues(t *testing.T) {
	base, s := setupObjects(t)
	logs := &syncBuf{}
	s.Log = slog.New(slog.NewJSONHandler(logs, nil))
	ctx := tenant.Background()
	key := bytes.Repeat([]byte{7}, 32)
	newReplica := func() (*secret.Store, *integration.Live) {
		v, err := secret.NewValues(base.pool, key, nil)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := secret.NewStore(secret.StoreConfig{Values: v, Masker: secret.NewSet(nil)})
		live, err := integration.NewLive(ctx, base.pool, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		return st, live
	}
	storeA, _ := newReplica()
	s.Values, _ = secret.NewValues(base.pool, key, nil)
	s.Integrations = integration.Env{Store: storeA}
	// declared before it has a value: applied with the status missing and a hint
	res, err := integration.Apply(ctx, base.pool, []byte(dbRegistry), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, s.Integrations)
	if err != nil || res.Secrets[0].Status != secret.StatusMissing || !strings.Contains(res.Secrets[0].Reason, "agentctl secrets set jira-token") {
		t.Fatalf("apply %+v %v", res, err)
	}
	storeB, liveB := newReplica()
	jira, _ := secret.ParseRef("db:jira-token")
	if _, err := storeB.Value(ctx, jira); err == nil {
		t.Fatal("a value before it is set")
	}

	put := func(token, name, body string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPut, base.srv.URL+"/v1/secrets/"+name+"/value", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		out := map[string]any{}
		_ = jsonUnmarshal(raw, &out)
		return resp.StatusCode, out
	}
	const value = "canary-db-value-0123456789"
	if code, out := put("platform-token", "jira-token", `{"value":"`+value+`"`); code != http.StatusBadRequest || out["error"] != "invalid body" {
		t.Fatalf("broken body: %d %v", code, out)
	}
	if code, out := put("platform-token", "jira-token", `{"value":"short"}`); code != http.StatusUnprocessableEntity || out["code"] != "too_short" {
		t.Fatalf("short: %d %v", code, out)
	}
	if code, out := put("platform-token", "Jira_Token", `{"value":"`+value+`"}`); code != http.StatusUnprocessableEntity || out["code"] != "invalid_name" {
		t.Fatalf("name: %d %v", code, out)
	}
	if code, out := put("platform-token", "jira-token", `{"value":"`+strings.Repeat("x", secret.MaxValueBytes+1)+`"}`); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d %v", code, out)
	}
	if code, _ := put("alice-token", "jira-token", `{"value":"`+value+`"}`); code != http.StatusForbidden {
		t.Fatalf("outside the platform: %d", code)
	}
	if code, out := put("platform-token", "jira-token", `{"value":"`+value+`"}`); code != http.StatusNoContent {
		t.Fatalf("put: %d %v", code, out)
	}
	// the other replica reads it within 2 seconds: Live polls once a second
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := liveB.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if v, err := storeB.Value(ctx, jira); err == nil && v == value {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the other replica does not read the value within 2 seconds")
		}
		time.Sleep(100 * time.Millisecond)
	}

	code, out := call(t, base, http.MethodGet, "/v1/secrets", "platform-token", nil)
	list := out["secrets"].([]any)
	first := list[0].(map[string]any)
	if code != http.StatusOK || len(list) != 1 || first["name"] != "jira-token" || first["backend"] != "db" || first["value_set_by"] != "ops" ||
		first["servers"].([]any)[0] != "jira" || out["backends"].(map[string]any)["db"] != true {
		t.Fatalf("list %d %v", code, out)
	}
	if code, one := call(t, base, http.MethodGet, "/v1/secrets/jira-token", "platform-token", nil); code != http.StatusOK || one["ref"] != "db:jira-token" {
		t.Fatalf("one %d %v", code, one)
	}
	// a secret of the installation is in the log of the installation, set by its operator
	inst := tenant.System(ctx, tenant.Installation)
	var audits int
	_ = base.pool.QueryRow(inst, `SELECT count(*) FROM audit_log WHERE action = 'secret.set' AND target = 'db:jira-token'
		AND org_id IS NULL AND actor_kind = 'operator' AND actor_token = 'ops'`).Scan(&audits)
	if audits != 1 {
		t.Fatalf("audits %d", audits)
	}
	for _, p := range []string{"/v1/secrets", "/v1/secrets/jira-token"} {
		if code, _ := call(t, base, http.MethodGet, p, "alice-token", nil); code != http.StatusForbidden {
			t.Fatalf("%s outside the platform: %d", p, code)
		}
	}
	if code, _ := call(t, base, http.MethodPost, "/v1/secrets/rekey", "platform-token", map[string]any{}); code != http.StatusOK {
		t.Fatalf("rekey %d", code)
	}
	if code, _ := call(t, base, http.MethodDelete, "/v1/secrets/jira-token/value", "platform-token", nil); code != http.StatusNoContent {
		t.Fatalf("delete %d", code)
	}
	if code, _ := call(t, base, http.MethodDelete, "/v1/secrets/jira-token/value", "platform-token", nil); code != http.StatusNotFound {
		t.Fatalf("delete again %d", code)
	}
	var deleted, rekeyed, carries int
	_ = base.pool.QueryRow(inst, `SELECT count(*) FILTER (WHERE action = 'secret.delete'), count(*) FILTER (WHERE action = 'secret.rekey'),
		count(*) FILTER (WHERE l::text LIKE '%' || $1 || '%') FROM audit_log l`, value).Scan(&deleted, &rekeyed, &carries)
	if deleted != 1 || rekeyed != 1 || carries != 0 {
		t.Fatalf("delete %d, rekey %d, rows with the value %d", deleted, rekeyed, carries)
	}
	if err := liveB.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := storeB.Status(jira); st != secret.StatusMissing {
		t.Fatalf("after delete: %s", st)
	}
	// no answer and no line of the log ever carries the value
	if strings.Contains(logs.String(), value) {
		t.Fatalf("the log carries the value: %s", logs.String())
	}
	if _, all := call(t, base, http.MethodGet, "/v1/secrets", "platform-token", nil); strings.Contains(toJSON(all), "canary") {
		t.Fatal("the list carries the value")
	}
	// without the master key: writes are 409
	s.Values = nil
	if code, out := put("platform-token", "jira-token", `{"value":"`+value+`"}`); code != http.StatusConflict || out["code"] != "backend_disabled" {
		t.Fatalf("no key: %d %v", code, out)
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
