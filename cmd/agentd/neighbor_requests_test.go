package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// recordsKnown is the last migration of 0.40.0, the first release that knows records in an answer.
const recordsKnown = 93

// A system the package describes by requests: what the owner agreed to at the earlier core holds at this one. A
// function with records the earlier core closes, for it would give the answer without them, and once agreed to here it
// stays agreed to here.
func TestNeighborRequests(t *testing.T) {
	earlier := os.Getenv("CHARTER_NEIGHBOR_AGENTD")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	const key = "made-up-key-0123456789"
	crm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"id":"me","items":[{"id":"D-1"}]}`)
	}))
	defer crm.Close()
	port := crm.URL[strings.LastIndex(crm.URL, ":")+1:]
	pool, ctx := testdb.New(t), tenant.Background()
	alice := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice")
	if _, err := pool.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member') ON CONFLICT DO NOTHING`, tenant.DefaultOrg, alice); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("cookie-of-alice"))
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, person, subject, account_id, expires_at) VALUES ($1, 'alice', 'sub-alice', $2, now() + interval '1 hour')`,
		hex.EncodeToString(sum[:]), alice); err != nil {
		t.Fatal(err)
	}
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
owners: {enabled: true, allow_http: true, ports: [` + port + `], private_networks: [127.0.0.0/8, "::1/128"]}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	publish := func(version, answer, more string) {
		t.Helper()
		y, bad := integration.ParseOwnSystem("crm", []byte(`title: CRM
auth: {fields: [{name: key, secret: true}], headers: [{name: X-Api-Key, value: "{key}"}]}
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /me}}
  deals: {title: Deals, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /deals}, answer: `+answer+`}
`+more))
		if len(bad) > 0 {
			t.Fatal(bad)
		}
		b, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"digest": {Name: "digest", Level: 3, ModelClass: "c", Autonomy: "suggest", Tools: []string{"crm.deals"}}},
			Systems: integration.OwnSystems{"crm": y}})
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: "seller", Team: "t", OwnerID: alice}, version, "sha", b); err != nil {
			t.Fatal(err)
		}
	}
	publish("1.0.0", `{ids: {path: "$.items[*].id", list: true}}`, "")
	const origin = "http://charter.example.com"
	env := append(coreEnv(pool, "http://127.0.0.1:9"), "CHARTER_PUBLIC_URL="+origin, "CHARTER_SECRETS_KEY=MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=",
		"CHARTER_TENANT_STRICT=") // an installation does not run strict, and a strict core does not poll the registry
	now, old := startCore(t, buildCore(t), env...), startEarlier(t, earlier, env...)

	type item struct {
		State, Digest string
		Functions     []struct{ Name, State string }
	}
	try := func(c *coreProcess, method, tail string, body any) (int, string, item) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, c.url+"/v1/agents/seller/systems/crm"+tail, bytes.NewReader(b))
		req.AddCookie(&http.Cookie{Name: "charter_session", Value: "cookie-of-alice"})
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Charter-Request", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var it item
		_ = json.Unmarshal(raw, &it)
		return resp.StatusCode, string(raw), it
	}
	call := func(c *coreProcess, method, tail string, body any) item {
		t.Helper()
		code, raw, it := try(c, method, tail, body)
		if code >= 300 {
			t.Fatalf("%s %s: %d %s", method, tail, code, raw)
		}
		return it
	}
	// is waits for the word of the other core, which comes by a poll
	is := func(when string, c *coreProcess, want string) {
		t.Helper()
		var it item
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if it = call(c, "GET", "", nil); len(it.Functions) == 1 && it.State == "ok" && it.Functions[0].State == want {
				return
			}
		}
		t.Fatalf("%s: %+v, want %s", when, it, want)
	}
	agree := func(c *coreProcess, digest string) {
		t.Helper()
		// the key entered at one core comes to the registry of the other by a poll as well
		var code int
		var raw string
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			code, raw, _ = try(c, "POST", "/consent", map[string]any{"digest": digest, "functions": map[string]any{"deals": map[string]any{}}})
			if code != http.StatusNotFound {
				break
			}
		}
		if code >= 300 {
			t.Fatalf("consent: %d %s", code, raw)
		}
	}
	entered := call(old, "PUT", "", map[string]any{"address": "http://localhost:" + port, "fields": map[string]string{"key": key}})
	if entered.State != "ok" {
		t.Fatalf("entered: %+v", entered)
	}
	agree(old, entered.Digest)
	is("agreed at the earlier core, there", old, "ok")
	is("agreed at the earlier core, here", now, "ok")

	const records = `{deals: {path: "$.items[*]", fields: {id: {path: "$.id"}}}}`
	publish("2.0.0", records, "")
	is("records for the first time, here", now, "changed")
	agree(now, call(now, "GET", "", nil).Digest)
	is("agreed here, here", now, "ok")
	// records came with 0.40, and a core that knows them gives them
	var know int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM core_replicas WHERE schema >= $1`, recordsKnown).Scan(&know); err != nil {
		t.Fatal(err)
	}
	there := "changed"
	if know == 2 {
		there = "ok"
	}
	is("agreed here, at the earlier core", old, there)
	is("after the earlier core looked, here", now, "ok")

	// how to try a system is nothing the owner agrees to: a core that does not know the canaries works as before
	publish("3.0.0", records, "canaries:\n  - {function: deals, sample: true}\n")
	is("canaries, here", now, "ok")
	is("canaries, at the earlier core", old, there)
}
