package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// keysEnv has two agents of alice, sorter and second, each allowed to read, with one key of hers.
type keysEnv struct {
	systemEnv
	key string
}

func newKeysEnv(t *testing.T) keysEnv {
	t.Helper()
	e := keysEnv{systemEnv: newSystemEnv(t, "    isolated_keys: true\n")}
	if _, err := e.pool.Exec(tenant.Background(), `INSERT INTO organization_members (org_id, account_id, role) VALUES ($1, $2, 'member'), ($1, $3, 'member') ON CONFLICT DO NOTHING`,
		tenant.DefaultOrg, e.alice, e.bob); err != nil {
		t.Fatal(err)
	}
	var pkg []byte
	if err := e.pool.QueryRow(tenant.Background(), `SELECT package FROM agent_versions WHERE agent = 'sorter'`).Scan(&pkg); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Apply(tenant.Background(), e.pool, registry.Agent{Name: "second", Team: "t", OwnerID: e.alice}, "1.0.0", "sha", pkg); err != nil {
		t.Fatal(err)
	}
	if code, v, _ := e.do(t, "PUT", "sorter/systems/tracker", "alice", map[string]any{"name": "Mine", "fields": map[string]string{"key": annaKey}}); code != 200 {
		t.Fatalf("enter: %d %+v", code, v)
	}
	e.key = e.one(t, `SELECT id::text FROM system_keys`)
	if code, v, _ := e.do(t, "PUT", "second/systems/tracker", "alice", map[string]any{"key": e.key}); code != 200 || v.of("get_issue") != "needs_consent:" {
		t.Fatalf("choose: %d %+v", code, v)
	}
	for _, a := range []string{"sorter", "second"} {
		e.agree(t, a)
	}
	return e
}

func (e keysEnv) agree(t *testing.T, agent string) {
	t.Helper()
	at := agent + "/systems/tracker"
	_, v, _ := e.do(t, "GET", at, "alice", nil)
	if code, x, raw := e.do(t, "POST", at+"/consent", "alice", map[string]any{"digest": v.Digest, "functions": map[string]any{"get_issue": map[string]any{}}}); code != 200 || x.of("get_issue") != "ok:" {
		t.Fatalf("agree for %s: %d %s", agent, code, raw)
	}
}

// goes says with whose key an agent reads, "" – it does not.
func (e keysEnv) goes(agent string) string {
	out, err := e.read(agent, e.alice)
	if err != nil {
		return ""
	}
	for _, who := range []string{"anna", "boris"} {
		if strings.Contains(out, who) {
			return who
		}
	}
	return out
}

func (e keysEnv) both(t *testing.T, when, sorter, second string) {
	t.Helper()
	if a, b := e.goes("sorter"), e.goes("second"); a != sorter || b != second {
		t.Errorf("%s: %q and %q, want %q and %q", when, a, b, sorter, second)
	}
}

func (e keysEnv) call(t *testing.T, method, path, who string, body any) (int, string) {
	t.Helper()
	code, raw := rawCall(t, e.env, method, path, who, body)
	if strings.Contains(raw, "MARK") {
		t.Fatalf("%s %s shows the key: %s", method, path, raw)
	}
	return code, raw
}

// One key is entered once and serves two agents: what one may do, and when it is taken away, is not of the other.
func TestSharedKey(t *testing.T) {
	e := newKeysEnv(t)
	e.both(t, "one key", "anna", "anna")
	code, raw := e.call(t, "GET", "/v1/me/keys", "alice", nil)
	var got struct{ Items []accesses.KeyItem }
	if _ = json.Unmarshal([]byte(raw), &got); code != 200 || len(got.Items) != 1 || got.Items[0].Name != "Mine" || got.Items[0].ActsAs != "anna" || len(got.Items[0].Agents) != 2 || got.Items[0].Agents[0].Reads != 1 {
		t.Fatalf("the panel: %d %s", code, raw)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values`); n != "1" {
		t.Errorf("%s values of one key", n)
	}
	if code, _, _ := e.do(t, "DELETE", "sorter/systems/tracker", "alice", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	e.both(t, "taken from one", "", "anna")
	// another key beside it takes nothing of the first
	if code, v, _ := e.do(t, "PUT", "sorter/systems/tracker", "alice", map[string]any{"name": "Service", "fields": map[string]string{"key": borisKey}}); code != 200 {
		t.Fatalf("a second key: %d %+v", code, v)
	}
	e.agree(t, "sorter")
	e.both(t, "two keys", "boris", "anna")
	if code, raw := e.call(t, "PATCH", "/v1/me/keys/"+e.key, "alice", map[string]any{"name": "service"}); code != http.StatusConflict || !strings.Contains(raw, "name_taken") {
		t.Errorf("a name twice: %d %s", code, raw)
	}
	if code, raw := e.call(t, "PATCH", "/v1/me/keys/"+e.key, "alice", map[string]any{"name": "x " + annaKey}); code != http.StatusUnprocessableEntity {
		t.Errorf("a name with the key in it: %d %s", code, raw)
	}
}

// Another value of a key works for all its agents at once; of another account it waits for the word of the owner at
// each of them, and nothing but that word lets them go on.
func TestReplaceKey(t *testing.T) {
	e := newKeysEnv(t)
	at := "/v1/me/keys/" + e.key
	if code, raw := e.call(t, "PUT", at, "alice", key("wrong-key-MARK-012345678")); code != 422 || !strings.Contains(raw, "not_accepted") {
		t.Errorf("a wrong key: %d %s", code, raw)
	}
	e.both(t, "a wrong key", "anna", "anna")
	if code, raw := e.call(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatalf("the same account: %d %s", code, raw)
	}
	e.both(t, "the same account", "anna", "anna")
	code, raw := e.call(t, "PUT", at, "alice", key(borisKey))
	if code != http.StatusConflict || !strings.Contains(raw, "account_changed") || !strings.Contains(raw, "sorter") || !strings.Contains(raw, "second") {
		t.Fatalf("another account: %d %s", code, raw)
	}
	if code, raw := e.call(t, "PUT", at, "alice", map[string]any{"fields": map[string]string{"key": borisKey}, "account": "same"}); code != http.StatusConflict {
		t.Errorf("the system says another, the person says the same: %d %s", code, raw)
	}
	e.both(t, "only asked", "anna", "anna")
	if code, raw := e.call(t, "PUT", at, "alice", another(borisKey)); code != 200 {
		t.Fatalf("another account: %d %s", code, raw)
	}
	e.both(t, "held", "", "")
	// neither a refusal of the system nor a check that goes well is the word of the owner
	id, rev := e.one(t, `SELECT id::text FROM system_connections WHERE agent = 'sorter'`), 0
	_ = e.pool.QueryRow(tenant.Background(), `SELECT key_rev FROM system_connections WHERE id = $1`, id).Scan(&rev)
	if err := e.systems.Refused(tenant.Background(), id, rev); err != nil {
		t.Fatal(err)
	}
	if code, raw := e.call(t, "POST", at+"/check", "alice", nil); code != 200 {
		t.Fatalf("check: %d %s", code, raw)
	}
	e.both(t, "checked", "", "")
	e.agree(t, "sorter")
	e.both(t, "agreed for one", "boris", "")
	e.agree(t, "second")
	e.both(t, "agreed for both", "boris", "boris")
	if n := e.one(t, `SELECT count(*)::text FROM secret_values`); n != "1" {
		t.Errorf("%s values left of one key", n)
	}
}

// The system refuses the key to one agent: the others with it stop too. An answer to a value that was replaced
// meanwhile marks nothing.
func TestRefusedKey(t *testing.T) {
	e := newKeysEnv(t)
	ctx := tenant.Background()
	id := e.one(t, `SELECT id::text FROM system_connections WHERE agent = 'sorter'`)
	var rev int
	_ = e.pool.QueryRow(ctx, `SELECT key_rev FROM system_connections WHERE id = $1`, id).Scan(&rev)
	if code, raw := e.call(t, "PUT", "/v1/me/keys/"+e.key, "alice", key(annaKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if err := e.systems.Refused(ctx, id, rev); err != nil {
		t.Fatal(err)
	}
	e.both(t, "a late refusal", "anna", "anna")
	if err := e.systems.Refused(ctx, id, rev+1); err != nil {
		t.Fatal(err)
	}
	e.both(t, "refused", "", "")
	if s := e.one(t, `SELECT state FROM system_keys`); s != "refused" {
		t.Errorf("the key is %s", s)
	}
	if code, raw := e.call(t, "POST", "/v1/me/keys/"+e.key+"/check", "alice", nil); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	e.both(t, "works again", "anna", "anna")
}

// A key that goes stops its agents, unless its person moves them to another one; an administrator takes any back.
func TestDeleteKey(t *testing.T) {
	t.Run("moved", func(t *testing.T) {
		e := newKeysEnv(t)
		code, raw := e.call(t, "POST", "/v1/me/keys", "alice", map[string]any{"system": "tracker", "name": "Again", "fields": map[string]string{"key": annaKey}})
		var to accesses.KeyItem
		if _ = json.Unmarshal([]byte(raw), &to); code != 200 || len(to.Agents) != 0 {
			t.Fatalf("add: %d %s", code, raw)
		}
		if code, raw := e.call(t, "DELETE", "/v1/me/keys/"+e.key+"?move_to="+to.ID, "alice", nil); code != http.StatusNoContent {
			t.Fatalf("move: %d %s", code, raw)
		}
		e.both(t, "moved", "anna", "anna")
		if n := e.one(t, `SELECT count(*)::text FROM system_keys`); n != "1" {
			t.Errorf("%s keys", n)
		}
	})
	t.Run("gone", func(t *testing.T) {
		e := newKeysEnv(t)
		if code, raw := e.call(t, "DELETE", "/v1/me/keys/"+e.key, "alice", nil); code != http.StatusNoContent {
			t.Fatalf("%d %s", code, raw)
		}
		e.both(t, "gone", "", "")
		if n := e.one(t, `SELECT count(*)::text FROM secret_values`); n != "0" {
			t.Errorf("%s values left", n)
		}
	})
	t.Run("taken back", func(t *testing.T) {
		e := newKeysEnv(t)
		code, raw := e.call(t, "GET", "/v1/organization/keys", "cli-token", nil)
		if code != 200 || !strings.Contains(raw, e.key) || !strings.Contains(raw, "second") || strings.Contains(raw, "Mine") {
			t.Fatalf("what the administrator sees: %d %s", code, raw)
		}
		if code, _ := e.call(t, "DELETE", "/v1/organization/keys/"+e.key, "bob", nil); code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("a member takes a key back: %d", code)
		}
		if code, raw := e.call(t, "DELETE", "/v1/organization/keys/"+e.key, "cli-token", nil); code != http.StatusNoContent {
			t.Fatalf("%d %s", code, raw)
		}
		e.both(t, "taken back", "", "")
		if code, raw := e.call(t, "GET", "/v1/me/keys", "alice", nil); code != 200 || !strings.Contains(raw, `"state":"revoked"`) || !strings.Contains(raw, "revoked_at") {
			t.Errorf("what the person sees: %d %s", code, raw)
		}
		// a new value makes the key work, its agents wait to be connected
		if code, raw := e.call(t, "PUT", "/v1/me/keys/"+e.key, "alice", key(annaKey)); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		e.both(t, "entered again", "", "")
	})
}

// Nobody else sees, chooses or changes a key: neither another person nor a token nor an administrator.
func TestKeysOfOthers(t *testing.T) {
	e := newKeysEnv(t)
	at := "/v1/me/keys/" + e.key
	if code, raw := e.call(t, "GET", "/v1/me/keys", "bob", nil); code != 200 || strings.Contains(raw, e.key) {
		t.Errorf("bob sees it: %d %s", code, raw)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{{"PATCH", at, map[string]any{"name": "his"}}, {"PUT", at, key(borisKey)}, {"POST", at + "/check", nil}, {"DELETE", at, nil}} {
		if code, raw := e.call(t, c.method, c.path, "bob", c.body); code != http.StatusNotFound {
			t.Errorf("bob: %s %s: %d %s", c.method, c.path, code, raw)
		}
		if code, raw := e.call(t, c.method, c.path, "cli-token", c.body); code != http.StatusForbidden {
			t.Errorf("a token: %s %s: %d %s", c.method, c.path, code, raw)
		}
	}
	if code, v, _ := e.do(t, "PUT", "helper/systems/tracker", "bob", map[string]any{"key": e.key}); code != http.StatusNotFound || v.Code != "key_unknown" {
		t.Errorf("bob chooses it: %d %+v", code, v)
	}
	if _, _, raw := e.do(t, "GET", "sorter/systems/tracker", "cli-token", nil); strings.Contains(raw, "Mine") {
		t.Errorf("an administrator sees the name: %s", raw)
	}
	e.both(t, "after all of them", "anna", "anna")
}

// Everything done to a key is in the audit log: who, which system and which agents, never the name or the value.
func TestKeyAudit(t *testing.T) {
	e := newKeysEnv(t)
	at := "/v1/me/keys/" + e.key
	for _, c := range []struct {
		action, method, path, who string
		body                      any
		want                      string
	}{
		{"key.set", "POST", "/v1/me/keys", "alice", map[string]any{"system": "tracker", "name": "SecondName", "fields": map[string]string{"key": borisKey}}, `"system": "tracker"`},
		{"key.renamed", "PATCH", at, "alice", map[string]any{"name": "OtherName"}, `"system": "tracker"`},
		{"key.checked", "POST", at + "/check", "alice", nil, `"state": "ok"`},
		{"key.replaced", "PUT", at, "alice", another(borisKey), `"account": "other"`},
		{"key.deleted", "DELETE", at, "alice", nil, `"second"`},
	} {
		if code, raw := e.call(t, c.method, c.path, c.who, c.body); code >= 300 {
			t.Fatalf("%s: %d %s", c.action, code, raw)
		}
		got := e.one(t, `SELECT details::text FROM audit_log WHERE action = $1 ORDER BY at DESC, id DESC LIMIT 1`, c.action)
		if !strings.Contains(got, c.want) || strings.Contains(got, "Name") || strings.Contains(got, "MARK") {
			t.Errorf("%s: %s", c.action, got)
		}
	}
	left := e.one(t, `SELECT id::text FROM system_keys`)
	if code, raw := e.call(t, "DELETE", "/v1/organization/keys/"+left, "cli-token", nil); code != http.StatusNoContent {
		t.Fatalf("%d %s", code, raw)
	}
	if got := e.one(t, `SELECT target FROM audit_log WHERE action = 'key.revoked'`); got != "key:"+left {
		t.Errorf("key.revoked: %s", got)
	}
}

// A key that is not kept leaves a trace too: else one could learn whose a key is and nobody would know.
func TestRejectedKeyAudit(t *testing.T) {
	e := newKeysEnv(t)
	at := "/v1/me/keys/" + e.key
	said := func(v string) map[string]any {
		return map[string]any{"system": "tracker", "name": "Mine", "fields": map[string]string{"key": v}}
	}
	n := 0
	for _, c := range []struct {
		method, path string
		body         any
		code         int
		want         []string
	}{
		{"PUT", at, key("MARK-of-no-system-0123"), 422, []string{`"outcome": "not_accepted"`}},
		{"PUT", at, key(borisKey), 409, []string{`"outcome": "account_changed"`, `"acts_as": "boris"`}},
		{"POST", "/v1/me/keys", said(borisKey), 409, []string{`"outcome": "name_taken"`, `"acts_as": "boris"`}},
		{"PUT", "/v1/agents/sorter/systems/tracker", key(borisKey), 409, []string{`"outcome": "account_changed"`, `"acts_as": "boris"`}},
	} {
		if code, raw := e.call(t, c.method, c.path, "alice", c.body); code != c.code {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, raw)
		}
		n++
		got := e.one(t, `SELECT count(*) || ' ' || (array_agg(target || ' ' || (actor_account = $1) || ' ' || details::text ORDER BY at DESC, id DESC))[1] FROM audit_log WHERE action = 'key.rejected'`, e.alice)
		for _, w := range append(c.want, strconv.Itoa(n)+" system:tracker true ") {
			if !strings.Contains(got, w) {
				t.Errorf("%s %s: no %q in %s", c.method, c.path, w, got)
			}
		}
		if strings.Contains(got, "MARK") || strings.Contains(got, borisKey) {
			t.Errorf("the key is in the log: %s", got)
		}
	}
	e.both(t, "nothing was kept", "anna", "anna")
	// one that is kept, and one that is chosen, are no rejected ones
	if code, raw := e.call(t, "PUT", at, "alice", key(annaKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if got := e.one(t, `SELECT count(*)::text FROM audit_log WHERE action = 'key.rejected'`); got != strconv.Itoa(n) {
		t.Errorf("%s rejected keys, want %d", got, n)
	}
}

// A person types so many keys in an hour and no more: the system is not asked about the rest, and it stops nobody else.
func TestKeyTries(t *testing.T) {
	e := newKeysEnv(t)
	try := func(who string) (int, string) {
		return e.call(t, "POST", "/v1/me/keys", who, map[string]any{"system": "tracker", "fields": map[string]string{"key": "MARK-of-no-system-0123"}})
	}
	// one was typed to make the environment
	var wg sync.WaitGroup
	var refused atomic.Int32
	for range 32 {
		wg.Go(func() {
			if code, _ := try("alice"); code == http.StatusTooManyRequests {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	if n := refused.Load(); n != 3 {
		t.Errorf("%d of 32 refused, want 3", n)
	}
	asked := e.srv.Count("list_projects")
	if code, raw := try("alice"); code != http.StatusTooManyRequests || !strings.Contains(raw, "too_many_tries") || e.srv.Count("list_projects") != asked {
		t.Errorf("after the hour is full: %d %s", code, raw)
	}
	if code, raw := try("bob"); code != http.StatusUnprocessableEntity {
		t.Errorf("another person: %d %s", code, raw)
	}
	// a kept key is checked and chosen as before
	if code, raw := e.call(t, "POST", "/v1/me/keys/"+e.key+"/check", "alice", nil); code != 200 {
		t.Errorf("the check of a kept key: %d %s", code, raw)
	}
	if _, err := e.pool.Exec(tenant.System(tenant.Background(), tenant.Work), `UPDATE integration_access_requests SET minute = minute - interval '62 minutes'`); err != nil {
		t.Fatal(err)
	}
	if code, raw := try("alice"); code != http.StatusUnprocessableEntity {
		t.Errorf("an hour later: %d %s", code, raw)
	}
}

// A key no agent works with is known to the masker as any other.
func TestLooseKeyIsMasked(t *testing.T) {
	e := newSystemEnv(t, "    isolated_keys: true\n")
	if code, raw := rawCall(t, e.env, "POST", "/v1/me/keys", "alice", map[string]any{"system": "tracker", "fields": map[string]string{"key": annaKey}}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	found := false
	for _, r := range e.live.Snapshot().LiteralRefs() {
		found = found || strings.Contains(r.String(), integration.KeySecretPrefix)
	}
	if !found {
		t.Error("the value of a loose key is not loaded")
	}
}

// Changes of one key at once leave neither a lock in a circle nor an agent between two values.
func TestKeyRaces(t *testing.T) {
	e := newKeysEnv(t)
	ctx := tenant.Background()
	carol := testdb.Account(t, e.pool, "https://idp.example", "sub-carol", "carol")
	by := audit.Actor{Name: "alice", Account: e.alice, Kind: audit.KindPerson}
	id := uuid.MustParse(e.key)
	var wg sync.WaitGroup
	run := func(f func(context.Context) error) {
		wg.Go(func() {
			if err := f(ctx); err != nil && (strings.Contains(err.Error(), "deadlock") || strings.Contains(err.Error(), "40P01")) {
				t.Error(err)
			}
		})
	}
	for range 4 {
		run(func(ctx context.Context) error {
			_, _, err := e.systems.ReplaceKey(ctx, by, e.alice, id, accesses.Given{Values: map[string]string{"key": annaKey}})
			return err
		})
		run(func(ctx context.Context) error { _, err := e.systems.CheckKey(ctx, by, e.alice, id); return err })
		run(func(ctx context.Context) error {
			_, err := e.systems.Connect(ctx, by, e.alice, accesses.SystemTarget{Agent: "second", Owner: e.alice, System: "tracker", Functions: []string{"get_issue"}}, accesses.Given{Key: id})
			return err
		})
	}
	run(func(ctx context.Context) error {
		return (&registry.Store{Pool: e.pool}).Transfer(ctx, "sorter", carol, by)
	})
	wg.Wait()
	if n := e.one(t, `SELECT count(*)::text FROM system_connections c JOIN system_keys k ON k.id = c.key_id WHERE c.state <> 'revoked' AND NOT EXISTS (SELECT 1 FROM secret_values v WHERE v.name LIKE k.values_name || '-%')`); n != "0" {
		t.Errorf("%s agents with a key without a value", n)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values`); n != "1" {
		t.Errorf("%s values of one key", n)
	}
}

// What was agreed for the draft of an agent was for the account of then: another one takes it away as well.
func TestHeldAgreementOfDraft(t *testing.T) {
	e := newKeysEnv(t)
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE system_connections SET draft = jsonb_build_object('object', gen_random_uuid(), 'functions', functions, 'schemas', schemas) WHERE agent = 'sorter'`); err != nil {
		t.Fatal(err)
	}
	if code, raw := e.call(t, "PUT", "/v1/me/keys/"+e.key, "alice", another(borisKey)); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	e.agree(t, "sorter")
	if got := e.one(t, `SELECT coalesce(draft::text, 'none') || ' ' || held_reason FROM system_connections WHERE agent = 'sorter'`); got != "none " {
		t.Errorf("the draft goes on by the word for another account: %s", got)
	}
}

// A key that was refused and works again works for every agent with it, whichever of them its owner chose it at.
func TestChosenAgainAfterRefusal(t *testing.T) {
	e := newKeysEnv(t)
	if _, err := e.pool.Exec(tenant.Background(), `WITH k AS (UPDATE system_keys SET state = 'refused') UPDATE system_connections SET state = 'refused'`); err != nil {
		t.Fatal(err)
	}
	if code, v, raw := e.do(t, "PUT", "second/systems/tracker", "alice", map[string]any{"key": e.key}); code != 200 || v.State != "ok" {
		t.Fatalf("choose: %d %s", code, raw)
	}
	e.both(t, "the key works again", "anna", "anna")
}

// The name a person gave by mistake never becomes the key itself.
func TestReplaceWithTheName(t *testing.T) {
	e := newKeysEnv(t)
	at := "/v1/me/keys/" + e.key
	if code, raw := rawCall(t, e.env, "PATCH", at, "alice", map[string]any{"name": borisKey}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, raw := rawCall(t, e.env, "PUT", at, "alice", another(borisKey)); code != http.StatusUnprocessableEntity || !strings.Contains(raw, "name_holds_key") {
		t.Errorf("%d %s", code, raw)
	}
	e.both(t, "refused", "anna", "anna")
}
