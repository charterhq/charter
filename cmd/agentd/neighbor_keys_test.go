package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/testmcp"
)

// The core of an earlier release knows a key as a part of one connection. What it does with a connection whose key
// serves another agent too, at this core, takes nothing from the other: it enters a key, takes one back, hands the
// agent over. Since 0.39 a key is of a person, and there is nothing of this to check.
func TestNeighborKeys(t *testing.T) {
	earlier := os.Getenv("CHARTER_NEIGHBOR_AGENTD")
	if earlier == "" {
		t.Skip("CHARTER_NEIGHBOR_AGENTD is not set: .github/neighbor.sh together")
	}
	const anna, boris = "anna-key-0123456789", "boris-key-0123456789"
	pool, ctx := testdb.New(t), tenant.Background()
	tracker := testmcp.Start(t, testmcp.Config{Read: []string{"list_projects", "get_issue", "whoami"}, Header: "X-Key", Keys: map[string]string{"anna": anna, "boris": boris},
		Answers: map[string]string{"list_projects": `[{"key":"OPS"}]`, "whoami": `{"login":"{key}"}`, "get_issue": `{}`}})
	alice, bob := testdb.Account(t, pool, "https://idp.example", "sub-alice", "alice"), testdb.Account(t, pool, "https://idp.example", "sub-bob", "bob")
	for person, id := range map[string]any{"alice": alice, "bob": bob} {
		if _, err := pool.Exec(ctx, `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member') ON CONFLICT DO NOTHING`, tenant.DefaultOrg, id); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("cookie-of-" + person))
		if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, person, subject, account_id, expires_at) VALUES ($1, $2, $3, $4, now() + interval '1 hour')`,
			hex.EncodeToString(sum[:]), person, "sub-"+person, id); err != nil {
			t.Fatal(err)
		}
	}
	pkg, _ := json.Marshal(run.Package{Scenarios: map[string]run.Scenario{"sort": {Name: "sort", Level: 3, ModelClass: "c", Autonomy: "suggest", Tools: []string{"tracker.get_issue"}}}})
	for _, a := range []string{"sorter", "second"} {
		if _, err := registry.Apply(ctx, pool, registry.Agent{Name: a, Team: "t", OwnerID: alice}, "1.0.0", "sha", pkg); err != nil {
			t.Fatal(err)
		}
	}
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
systems:
  - name: tracker
    title: Tracker
    mcp: {url: "` + tracker.URL + `"}
    addresses: ["https://tracker.example.com"]
    isolated_keys: true
    auth:
      fields: [{name: key, secret: true}]
      headers: [{name: X-Key, value: "{key}"}]
    check: {function: list_projects, expect: "$[0].key"}
    acts_as: {function: whoami, path: "$.login"}
    links:
      - url: "/browse/{id}"
        read: {function: get_issue, args: {id: "{id}"}, text: "$.text"}
    functions:
      list_projects: {title: "List projects", effect: read}
      whoami: {title: "Whose key it is", effect: read}
      get_issue: {title: "Read an issue", effect: read}
`
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "pat", Platform: true}, integration.Options{}, integration.Env{}); err != nil {
		t.Fatal(err)
	}
	const origin = "http://charter.example.com"
	env := append(coreEnv(pool, "http://127.0.0.1:9"), "CHARTER_PUBLIC_URL="+origin, "CHARTER_SECRETS_KEY=MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=")
	now := startCore(t, buildCore(t), env...)
	// an installation does not run strict, and 0.33 polls the registry without the organization of its work
	old := startEarlier(t, earlier, append(env, "CHARTER_TENANT_STRICT=")...)

	type item struct {
		State, Digest, Code string
		// of a system whose links are read: at this core, and at the one before State alone
		Reads []struct {
			State string
			Key   *struct{ ID string }
		}
		ActsAs    string `json:"acts_as"`
		Held      string `json:"held_reason"`
		Functions []struct{ Name, State string }
	}
	call := func(c *coreProcess, method, path, who string, body any) (int, item) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, c.url+path, bytes.NewReader(b))
		if who == "" {
			req.Header.Set("Authorization", "Bearer a-token-of-the-test")
		} else {
			req.AddCookie(&http.Cookie{Name: "charter_session", Value: "cookie-of-" + who})
			req.Header.Set("Origin", origin)
			req.Header.Set("X-Charter-Request", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(raw), anna) || strings.Contains(string(raw), boris) {
			t.Fatalf("%s %s shows a key", method, path)
		}
		var it item
		_ = json.Unmarshal(raw, &it)
		if resp.StatusCode >= 300 && it.Code == "" {
			it.Code = string(raw)
		}
		return resp.StatusCode, it
	}
	at := func(agent string) string { return "/v1/agents/" + agent + "/systems/tracker" }
	must := func(c *coreProcess, method, path, who string, body any) item {
		t.Helper()
		code, it := call(c, method, path, who, body)
		if code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, code, it.Code)
		}
		return it
	}
	typed := func(v string) map[string]any {
		return map[string]any{"address": "https://tracker.example.com", "fields": map[string]string{"key": v}}
	}
	// goes says whose key this core sends for the agent now; the word of the other core comes by a poll
	goes := func(when, agent, want string) {
		t.Helper()
		var it item
		var code int
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if code, it = call(now, "POST", at(agent)+"/check", "alice", nil); code == 200 && it.State == "ok" && it.ActsAs == want {
				return
			}
		}
		t.Errorf("%s: %s goes as %q %s (%d %s), want %q", when, agent, it.ActsAs, it.State, code, it.Code, want)
	}
	one := func(q string) (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	share := func(agent, key string) {
		t.Helper()
		it := must(now, "PUT", at(agent), "alice", map[string]any{"key": key, "account": "other"})
		must(now, "POST", at(agent)+"/consent", "alice", map[string]any{"digest": it.Digest, "functions": map[string]any{"get_issue": map[string]any{}}})
	}

	// a key for links entered at the earlier core reads them at this one, replaced there too; gone here, it is gone there
	const links = "/v1/me/systems/tracker"
	code, it := call(old, "GET", links, "alice", nil)
	if code == 200 && len(it.Reads) > 0 {
		t.Skip("the earlier core keeps keys apart from connections, as this one does")
	}
	if code == 200 { // the oldest release reads no links
		if it.State != "no_access" {
			t.Fatalf("links before any key: %s", it.State)
		}
		reads := func(when, want string) string {
			t.Helper()
			r := must(now, "GET", links, "alice", nil).Reads
			if len(r) != 1 || r[0].State != want {
				t.Fatalf("%s: links are read by %+v, want %s", when, r, want)
			}
			if r[0].Key == nil {
				return ""
			}
			return r[0].Key.ID
		}
		gone := func(when string) {
			t.Helper()
			if it := must(old, "GET", links, "alice", nil); it.State != "no_access" {
				t.Errorf("%s, and the earlier core has it: %s", when, it.State)
			}
		}
		must(old, "PUT", links, "alice", typed(anna))
		id := reads("entered there", "ok")
		must(old, "PUT", links, "alice", typed(anna))
		if again := reads("replaced there", "ok"); again != id {
			t.Errorf("a key replaced at the earlier core is a second one")
		}
		must(old, "DELETE", links, "alice", nil)
		reads("removed there", "no_key")
		must(old, "PUT", links, "alice", typed(anna))
		must(now, "PUT", "/v1/me/keys/"+reads("entered again", "ok"), "alice", typed(anna))
		gone("replaced here")
		must(now, "DELETE", "/v1/me/keys/"+reads("replaced here", "ok"), "alice", nil)
		must(old, "PUT", links, "alice", typed(anna))
		must(now, "DELETE", "/v1/me/keys/"+reads("entered once more", "ok"), "alice", nil)
		gone("deleted here")
		if n := one(`SELECT count(*)::text FROM secret_values`); n != "0" {
			t.Errorf("%s values are left", n)
		}
	}

	must(now, "PUT", at("sorter"), "alice", typed(anna))
	shared := one(`SELECT id::text FROM system_keys`)
	share("sorter", shared)
	share("second", shared)
	goes("one key", "sorter", "anna")
	goes("one key", "second", "anna")

	// a key entered at the earlier core is of that agent alone
	must(old, "PUT", at("sorter"), "alice", typed(boris))
	goes("entered at the earlier core", "sorter", "boris")
	goes("entered at the earlier core", "second", "anna")
	if n := one(`SELECT count(*)::text FROM system_keys WHERE state = 'ok'`); n != "2" {
		t.Errorf("%s keys after a second one", n)
	}

	// taken back there from one, it stays with the other
	share("sorter", shared)
	must(old, "DELETE", at("sorter"), "alice", nil)
	goes("taken back at the earlier core", "second", "anna")
	if it := must(now, "GET", at("sorter"), "alice", nil); it.State != "revoked" && it.State != "no_access" {
		t.Errorf("taken back and still %s", it.State)
	}

	// handed over there, the agent leaves the key behind, and the new owner does not get it
	share("sorter", shared)
	must(old, "POST", "/v1/agents/sorter/transfer", "", map[string]any{"account": bob})
	goes("handed over at the earlier core", "second", "anna")
	if n := one(`SELECT count(*)::text FROM system_connections c JOIN system_keys k ON k.id = c.key_id WHERE c.agent = 'sorter' AND c.state <> 'revoked'`); n != "0" {
		t.Error("the agent of another owner keeps the key")
	}
	if code, it := call(now, "POST", at("sorter")+"/check", "bob", nil); code == 200 && it.State == "ok" {
		t.Error("the new owner goes with the key of the one before")
	}
}
