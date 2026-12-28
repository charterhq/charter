package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/oauth/oauthtest"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
	"github.com/charterhq/charter/internal/tools"
)

// newSignedAgentEnv is the tracker of the agents as a system their owners sign in to.
func newSignedAgentEnv(t *testing.T) signInEnv {
	t.Helper()
	e := signInEnv{keysEnv: newKeysEnv(t)}
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"list_projects", "get_issue", "whoami", "get_channel"}, Mutating: []string{"assign_issue"}, Header: "X-Who",
		Keys: map[string]string{"anna": "pat-0123456789", "boris": "rob-0123456789"}, Answers: map[string]string{"get_issue": `{"summary":"seen by {key}"}`}})
	to, _ := url.Parse(srv.URL)
	var at *oauthtest.Server
	at = oauthtest.New(t, &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.URL, r.Out.Host = to, to.Host
		r.Out.Header.Set("X-Who", "Bearer "+at.Holder(r.In)+"-0123456789")
	}})
	e.at = at
	y := *e.live.Snapshot().Systems["tracker"]
	y.URL, y.Origin, y.Title, y.Addresses, y.AnyTool = at.System(), at.URL, "Tracker", []string{}, true
	y.Auth.Headers = y.Auth.Headers[:1]
	y.ActsAs, y.Check.Function = nil, ""
	e.system = e.addOwn(t, tenant.DefaultOrg, &y, integration.KeysEach)
	how, _ := json.Marshal(map[string]any{"issuer": at.URL, "scopes": []string{"read"}})
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET sign_in = $1 WHERE id = $2`, how, e.system); err != nil {
		t.Fatal(err)
	}
	e.systems.PublicURL = e.env.srv.URL + "/"
	e.reread(t)
	return e
}

// signed takes a person through the page of the service.
func (e signInEnv) signed(t *testing.T, p person) string {
	t.Helper()
	code, m := e.ask(t, p, "POST", "/v1/me/sign-ins", map[string]any{"system": "tracker"})
	if code != http.StatusCreated {
		t.Fatalf("begin: %d %v", code, m)
	}
	back := strings.Replace(hop(t, p.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1)
	if to := hop(t, p.Client, back); !strings.Contains(to, "sign_in=") {
		t.Fatalf("came back to %s", to)
	}
	return m["id"].(string)
}

func (e signInEnv) agreed(t *testing.T, p person) string {
	t.Helper()
	id := e.signed(t, p)
	if code, m := e.ask(t, p, "PUT", "/v1/agents/sorter/systems/tracker", map[string]any{"sign_in": id, "account": "other", "name": "By the page"}); code != 200 {
		t.Fatalf("connect: %d %v", code, m)
	}
	e.agree(t, "sorter")
	return e.one(t, `SELECT id::text FROM system_keys WHERE name = 'By the page'`)
}

func TestSignInBecomesAKey(t *testing.T) {
	e := newSignedAgentEnv(t)
	alice := e.person(t, "alice")
	if _, m := e.ask(t, alice, "GET", "/v1/agents/sorter/systems/tracker", nil); fmt.Sprint(m["sign_in"]) != "map[host:"+strings.TrimPrefix(e.at.URL, "http://")+"]" {
		t.Errorf("the way in: %v", m["sign_in"])
	}
	// a model is told that there is no key to look for, while the card asks for something
	told := func() bool {
		t.Helper()
		st, err := e.systems.State(tenant.Background(), accesses.SystemTarget{Agent: "sorter", System: "tracker", Owner: e.alice})
		if err != nil {
			t.Fatal(err)
		}
		return st.SignIn
	}
	e.exec(t, `DELETE FROM system_connections WHERE agent = 'sorter'`)
	e.reread(t)
	if !told() {
		t.Error("a model sends the person for a key")
	}
	key := e.agreed(t, alice)
	if told() {
		t.Error("a model asks to sign in again")
	}
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("the agent reads as %q", who)
	}
	code, m := e.ask(t, alice, "GET", "/v1/me/keys?system=tracker", nil)
	items, _ := json.Marshal(m["items"])
	if code != 200 || !strings.Contains(string(items), `"renews":true,"set_at"`) && !strings.Contains(string(items), `"sign_in":true`) {
		t.Errorf("the keys: %d %s", code, items)
	}
	if got := e.one(t, `SELECT cardinality(secrets)::text || ' ' || (SELECT string_agg(substring(name FROM 41), ' ' ORDER BY name) FROM secret_values v WHERE v.name LIKE k.values_name || '%') FROM system_keys k WHERE id = $1`, key); got != "0 -access -refresh" {
		t.Errorf("kept as %s", got)
	}
	if code, m := e.ask(t, alice, "POST", "/v1/me/keys/"+key+"/check", nil); code != 200 || m["state"] != "ok" {
		t.Errorf("checked: %d %v", code, m)
	}
	// it is one key: a sign-in makes one, and both ways at once make none
	used := e.one(t, `SELECT id::text FROM sign_ins WHERE state = 'used'`)
	if code, m := e.ask(t, alice, "POST", "/v1/me/keys", map[string]any{"system": "tracker", "sign_in": used}); code != http.StatusGone {
		t.Errorf("used twice: %d %v", code, m)
	}
	next := e.signed(t, alice)
	if code, _ := e.ask(t, alice, "POST", "/v1/me/keys", map[string]any{"system": "tracker", "sign_in": next, "fields": map[string]string{"key": "x"}}); code != http.StatusBadRequest {
		t.Errorf("both: %d", code)
	}
	if code, m := e.ask(t, e.person(t, "bob"), "POST", "/v1/me/keys", map[string]any{"system": "tracker", "sign_in": next}); code != http.StatusGone {
		t.Errorf("that of another person: %d %v", code, m)
	}

	// signed in anew: the system does not say whose it is, so the person does; the sign-in waits for the answer
	code, m = e.ask(t, alice, "PUT", "/v1/me/keys/"+key, map[string]any{"sign_in": next})
	if code != http.StatusConflict || m["code"] != "account_changed" {
		t.Fatalf("anew: %d %v", code, m)
	}
	if code, m = e.ask(t, alice, "PUT", "/v1/me/keys/"+key, map[string]any{"sign_in": next, "account": "same"}); code != 200 {
		t.Fatalf("the same account: %d %v", code, m)
	}
	if who := e.goes("sorter"); who != "anna" {
		t.Errorf("after it the agent reads as %q", who)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values WHERE name LIKE 'key-%-access'`); n != "1" {
		t.Errorf("%s tokens are left", n)
	}

	// deleted: nothing of it stays
	if code, _ := e.ask(t, alice, "DELETE", "/v1/me/keys/"+key, nil); code >= 300 {
		t.Fatalf("delete: %d", code)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values WHERE name LIKE 'key-%-access' OR name LIKE 'key-%-refresh'`); n != "0" {
		t.Errorf("%s values are left", n)
	}
	if who := e.goes("sorter"); who != "" {
		t.Errorf("without a key it reads as %q", who)
	}
}

func (e signInEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(tenant.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// An administrator adds a server by signing in: nobody has to find a key first, and the others sign in to it after that.
func TestAddSystemBySignIn(t *testing.T) {
	e := newSignedAgentEnv(t)
	e.exec(t, `DELETE FROM org_systems`)
	e.exec(t, `UPDATE organization_members SET role = 'admin' WHERE account_id = $1`, e.alice)
	e.reread(t)
	alice, bob := e.person(t, "alice"), e.person(t, "bob")
	body := func(more map[string]any) map[string]any {
		m := map[string]any{"name": "desk", "title": "Desk", "url": e.at.System(), "auth": map[string]any{"type": "header"}, "allow_private": true}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	const at = "/v1/organization/systems"
	come := func(p person, m map[string]any) {
		t.Helper()
		if to := hop(t, p.Client, strings.Replace(hop(t, p.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1)); !strings.Contains(to, "sign_in=") {
			t.Fatalf("came back to %s", to)
		}
	}
	// a pasted key: the server says where people sign in, and so does Charter
	if code, m := e.ask(t, alice, "POST", at+"/check", body(map[string]any{"values": map[string]string{"key": "key-0123456789"}})); code != http.StatusUnprocessableEntity || m["code"] != "sign_in_needed" {
		t.Fatalf("by a key: %d %v", code, m)
	}
	if code, m := e.ask(t, bob, "POST", at+"/sign-in", body(nil)); code != http.StatusForbidden {
		t.Errorf("no administrator: %d %v", code, m)
	}
	if code, m := e.ask(t, alice, "POST", at+"/sign-in", body(map[string]any{"allow_private": false})); code != http.StatusForbidden || m["code"] != "address_private" {
		t.Errorf("an address nobody allowed: %d %v", code, m)
	}
	code, m := e.ask(t, alice, "POST", at+"/sign-in", body(nil))
	if code != http.StatusCreated || m["host"] != strings.TrimPrefix(e.at.URL, "http://") {
		t.Fatalf("begin: %d %v", code, m)
	}
	id := m["id"].(string)
	come(alice, m)
	if code, m = e.ask(t, alice, "POST", at+"/check", body(map[string]any{"sign_in": id, "values": map[string]string{"key": "key-0123456789"}})); code < 400 {
		t.Errorf("both: %d %v", code, m)
	}
	if code, m = e.ask(t, alice, "POST", at+"/check", body(map[string]any{"sign_in": id, "url": e.at.URL + "/other"})); code != http.StatusGone {
		t.Errorf("for another address: %d %v", code, m)
	}
	// the look at it takes nothing: the same sign-in adds it
	if code, m = e.ask(t, alice, "POST", at+"/check", body(map[string]any{"sign_in": id})); code != 200 || m["proof"] != "list" || m["reads"] != float64(4) {
		t.Fatalf("check: %d %v", code, m)
	}
	if code, m = e.ask(t, alice, "POST", at, body(map[string]any{"sign_in": id, "digest": m["digest"], "keys": "each", "key_name": "Desk"})); code != http.StatusCreated {
		t.Fatalf("add: %d %v", code, m)
	}
	if got := e.one(t, `SELECT (sign_in ->> 'issuer') || ' ' || (sign_in ->> 'resource') FROM org_systems WHERE name = 'desk'`); got != e.at.URL+" "+e.at.System() {
		t.Errorf("kept: %s", got)
	}
	if got := e.one(t, `SELECT k.state || ' ' || i.renews FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id WHERE k.system = 'desk'`); got != "ok true" {
		t.Errorf("the key of who added it: %s", got)
	}
	if got := e.one(t, `SELECT details ->> 'auth' FROM audit_log WHERE action = 'system.added'`); got != "sign_in" {
		t.Errorf("in the audit log: %s", got)
	}
	// it was for a server that was not there, and is for this one now
	if code, _ = e.ask(t, alice, "POST", "/v1/me/keys", map[string]any{"system": "desk", "sign_in": id}); code != http.StatusGone {
		t.Errorf("used twice: %d", code)
	}
	// another person of the organization
	if code, m = e.ask(t, bob, "POST", "/v1/me/sign-ins", map[string]any{"system": "desk"}); code != http.StatusCreated {
		t.Fatalf("bob begins: %d %v", code, m)
	}
	come(bob, m)
	if code, m = e.ask(t, bob, "POST", "/v1/me/keys", map[string]any{"system": "desk", "sign_in": m["id"]}); code != 200 {
		t.Fatalf("bob: %d %v", code, m)
	}
	if n := e.at.Calls("/register"); n != 1 {
		t.Errorf("registered %d times", n)
	}
}

// settled makes what the service gave last old enough to be known everywhere.
func (e signInEnv) settled(t *testing.T) {
	t.Helper()
	e.exec(t, `UPDATE key_sign_ins SET renewed_at = now() - interval '1 hour'`)
}

// Servers of a service hear of a new token and a new right one after another: a refusal right after a renewal ends
// nothing.
func TestSignInSettles(t *testing.T) {
	e := newSignedAgentEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.OneTime, k.Lag = true, 1200*time.Millisecond })
	key := e.agreed(t, e.person(t, "alice")) // the key is proved though the token is not known at once
	state := func() string { return e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key) }
	e.settled(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Lag = time.Hour })
	e.at.EndTokens()
	was := e.at.Calls("/token")
	for range 3 {
		if who := e.goes("sorter"); who != "" {
			t.Fatalf("not known yet: %q", who)
		}
	}
	if n := e.at.Calls("/token") - was; n != 1 || state() != "ok" {
		t.Fatalf("%d renewals, the key is %s", n, state())
	}
	// the token of now ends early and the right is not known yet
	e.exec(t, `UPDATE key_sign_ins SET expires_at = now() - interval '1 second'`)
	if who := e.goes("sorter"); who != "" || state() != "ok" {
		t.Fatalf("the right is not known yet: %q, the key is %s", who, state())
	}
	// long after it the same words are the last ones
	e.settled(t)
	e.exec(t, `UPDATE key_sign_ins SET next_try_at = NULL`)
	if who := e.goes("sorter"); who != "" || state() != "refused" {
		t.Fatalf("for good: %q, the key is %s", who, state())
	}
}

func TestSignInRenewed(t *testing.T) {
	e := newSignedAgentEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.OneTime = true })
	alice := e.person(t, "alice")
	key := e.agreed(t, alice)
	asked := func() int { return e.at.Calls("/token") }
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("reads as %q", who)
	}
	was := asked()

	// about to end: renewed before the call
	e.exec(t, `UPDATE key_sign_ins SET expires_at = now() + interval '1 second', renewed_at = now() - interval '1 hour'`)
	if who := e.goes("sorter"); who != "anna" || asked() != was {
		t.Fatalf("a client with a good token asks nobody: %q, %d", who, asked()-was)
	}
	other := e.anotherCore() // it has no client yet
	if tok, err := other.Token(tenant.Background(), key, 0); err != nil || tok.Rev != 2 || asked() != was+1 {
		t.Fatalf("about to end: %+v %v, %d requests", tok, err, asked()-was)
	}
	// the server ended the token before its time: the read goes again and nobody sees it
	e.settled(t)
	e.at.EndTokens()
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("ended early: %q", who)
	}
	if got := e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key); got != "ok" {
		t.Fatalf("the key is %s", got)
	}

	// the server is down: the key stays good, and it is not asked at once again
	e.settled(t)
	e.at.EndTokens()
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail = 503 })
	was = asked()
	for range 3 {
		if who := e.goes("sorter"); who != "" {
			t.Fatalf("down: %q", who)
		}
	}
	if n := asked() - was; n != 1 {
		t.Errorf("asked %d times", n)
	}
	if got := e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key); got != "ok" {
		t.Fatalf("while the server is down the key is %s", got)
	}
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail = 0 })
	e.exec(t, `UPDATE key_sign_ins SET next_try_at = NULL`)
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("up again: %q", who)
	}

	// the person took it back at the service
	e.settled(t)
	e.at.EndAll()
	if who := e.goes("sorter"); who != "" {
		t.Fatalf("taken back: %q", who)
	}
	if got := e.one(t, `SELECT k.state || ' ' || c.state FROM system_keys k JOIN system_connections c ON c.key_id = k.id WHERE k.id = $1`, key); got != "refused refused" {
		t.Fatalf("taken back: %s", got)
	}
	was = asked()
	_ = e.goes("sorter")
	if asked() != was {
		t.Error("it is asked again after the end")
	}
	// one sign-in, and the agent goes on with what was agreed
	next := e.signed(t, alice)
	if code, m := e.ask(t, alice, "PUT", "/v1/me/keys/"+key, map[string]any{"sign_in": next, "account": "same"}); code != 200 {
		t.Fatalf("anew: %d %v", code, m)
	}
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("after signing in anew: %q", who)
	}

	// the right was spent and the answer lost: nothing helps but the person
	e.settled(t)
	e.at.EndTokens()
	e.at.Set(func(k *oauthtest.Knobs) { k.CutAfter = true })
	_ = e.goes("sorter")
	if got := e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key); got != "ok" {
		t.Fatalf("an answer that was lost: %s", got)
	}
	e.exec(t, `UPDATE key_sign_ins SET next_try_at = NULL`)
	e.settled(t)
	_ = e.goes("sorter")
	if got := e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key); got != "refused" {
		t.Fatalf("then: %s", got)
	}
}

// anotherCore is the store of keys of another replica.
func (e signInEnv) anotherCore() *accesses.Systems {
	o := &accesses.Systems{Pool: e.pool, Values: e.systems.Values, Store: e.systems.Store, Live: e.systems.Live, Dial: e.systems.Dial, Mask: e.systems.Mask, Sync: e.systems.Sync, PublicURL: e.systems.PublicURL}
	return o
}

// A hundred calls of two cores at once with an ended token and a right that works once: one renewal.
func TestSignInRenewedOnce(t *testing.T) {
	e := newSignedAgentEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.OneTime = true })
	key := e.agreed(t, e.person(t, "alice"))
	cores := []*accesses.Systems{e.anotherCore(), e.anotherCore()}
	for round := range 3 {
		was := e.at.Calls("/token")
		e.settled(t)
		e.at.EndTokens()
		e.exec(t, `UPDATE key_sign_ins SET expires_at = now() - interval '1 second'`)
		var wg sync.WaitGroup
		got := make([]tools.Token, 100)
		errs := make([]error, 100)
		for i := range got {
			wg.Go(func() { got[i], errs[i] = cores[i%2].Token(tenant.Background(), key, 0) })
		}
		wg.Wait()
		for i := range got {
			if errs[i] != nil || got[i].Value != got[0].Value {
				t.Fatalf("call %d: %+v %v", i, got[i], errs[i])
			}
		}
		if n := e.at.Calls("/token") - was; n != 1 {
			t.Fatalf("round %d: %d renewals", round, n)
		}
		// a refusal of a token that was replaced meanwhile says nothing of the one there is
		if tok, err := cores[0].Token(tenant.Background(), key, got[0].Rev-1); err != nil || tok.Rev != got[0].Rev || e.at.Calls("/token") != was+1 {
			t.Fatalf("late: %+v %v", tok, err)
		}
	}
}

func TestSignInRenewalLeft(t *testing.T) {
	e := newSignedAgentEnv(t)
	key := e.agreed(t, e.person(t, "alice"))
	// a core went down with the lease: the others go on after it, and a caller that gives up waits no longer
	e.exec(t, `UPDATE key_sign_ins SET expires_at = now() - interval '1 second', lease = gen_random_uuid(), lease_until = now() + interval '1 second'`)
	ctx, stop := context.WithTimeout(tenant.Background(), 100*time.Millisecond)
	defer stop()
	if _, err := e.anotherCore().Token(ctx, key, 0); err == nil {
		t.Error("it did not wait")
	}
	if tok, err := e.anotherCore().Token(tenant.Background(), key, 0); err != nil || tok.Rev != 2 {
		t.Fatalf("after the lease: %+v %v", tok, err)
	}

	// a service that gives no right to renew
	e.at.Set(func(k *oauthtest.Knobs) { k.NoRenewal = true })
	next := e.signed(t, e.person(t, "alice"))
	if code, m := e.ask(t, e.person(t, "alice"), "PUT", "/v1/me/keys/"+key, map[string]any{"sign_in": next, "account": "same"}); code != 200 || m["renews"] != nil || m["token_ends_at"] == nil {
		t.Fatalf("no renewal: %d %v", code, m)
	}
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("while it lasts: %q", who)
	}
	e.exec(t, `UPDATE key_sign_ins SET expires_at = now() - interval '1 second'`)
	var u driver.Unauthorized
	if _, err := e.anotherCore().Token(tenant.Background(), key, 0); err == nil || !asUnauthorized(err, &u) {
		t.Fatalf("over: %v", err)
	}
	if _, err := e.anotherCore().Token(tenant.Background(), uuid.NewString(), 0); err == nil {
		t.Error("a key nobody has")
	}

	// a core of before puts a pasted key there and leaves the row beside it: it is no sign-in any more
	e.exec(t, `UPDATE system_keys SET values_name = 'key-' || gen_random_uuid(), secrets = '{key}' WHERE id = $1`, key)
	if _, err := e.anotherCore().Token(tenant.Background(), key, 0); err == nil || !asUnauthorized(err, &u) {
		t.Fatalf("a pasted key: %v", err)
	}
	if got := e.one(t, `SELECT count(*)::text FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id AND i.values_name = k.values_name`); got != "0" {
		t.Error("it passes for a sign-in")
	}
}

func asUnauthorized(err error, u *driver.Unauthorized) bool {
	v, ok := err.(driver.Unauthorized)
	*u = v
	return ok && v.Unauthorized()
}

// An agent that works once a month finds its access alive: it is renewed every week though nobody asks for it.
func TestSignInRenewedIdle(t *testing.T) {
	e := newSignedAgentEnv(t)
	key := e.agreed(t, e.person(t, "alice"))
	look := func(set string) int {
		t.Helper()
		e.exec(t, `UPDATE key_sign_ins SET next_try_at = NULL, `+set)
		was := e.at.Calls("/token")
		var wg sync.WaitGroup
		for _, c := range []*accesses.Systems{e.anotherCore(), e.anotherCore()} {
			wg.Go(func() {
				if err := c.RenewIdle(tenant.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		return e.at.Calls("/token") - was
	}
	if n := look(`renewed_at = now() - interval '6 days'`); n != 0 {
		t.Errorf("used in this week: %d renewals", n)
	}
	if n := look(`renewed_at = now() - interval '7 days'`); n != 1 {
		t.Errorf("idle for a week, two cores: %d renewals", n)
	}
	// a server that is down says nothing of the access
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail = 503 })
	if n := look(`renewed_at = now() - interval '8 days'`); n == 0 || e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key) != "ok" {
		t.Errorf("down: %d", n)
	}
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail = 0 })
	e.exec(t, `UPDATE organizations SET state = 'stopped', state_reason = 'x'`)
	if n := look(`renewed_at = now() - interval '8 days'`); n != 0 {
		t.Errorf("an organization that is stopped: %d", n)
	}
	e.exec(t, `UPDATE organizations SET state = 'active'`)
	e.exec(t, `UPDATE system_connections SET functions = '{}'`)
	if n := look(`renewed_at = now() - interval '8 days'`); n != 0 {
		t.Errorf("no agent works with it: %d", n)
	}
}

// The owner is told once, however many agents and cores there are, and once more after signing in anew.
func TestSignInTold(t *testing.T) {
	e := newSignedAgentEnv(t)
	alice := e.person(t, "alice")
	key := e.agreed(t, alice)
	if code, m := e.ask(t, alice, "PUT", "/v1/agents/second/systems/tracker", map[string]any{"key": key, "account": "other"}); code != 200 {
		t.Fatalf("the second agent: %d %v", code, m)
	}
	cores := []*accesses.Systems{e.anotherCore(), e.anotherCore()}
	look := func() string {
		t.Helper()
		was := e.ch.PostCalls()
		var wg sync.WaitGroup
		for _, c := range cores {
			c.Tell = e.s.Engine.TellOwner
			wg.Go(func() {
				if err := c.TellSignIns(tenant.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if e.ch.PostCalls() == was {
			return ""
		}
		if e.ch.PostCalls() > was+1 {
			t.Errorf("told %d times", e.ch.PostCalls()-was)
		}
		m, _ := e.ch.LastPost()
		return m.Target.Channel + ": " + m.Text
	}
	if s := look(); s != "" {
		t.Fatalf("nothing happened: %s", s)
	}
	end := func() {
		t.Helper()
		e.settled(t)
		e.at.EndAll()
		_ = e.goes("sorter")
		if got := e.one(t, `SELECT state FROM system_keys WHERE id = $1`, key); got != "refused" {
			t.Fatalf("the key is %s", got)
		}
	}
	// nobody proved their direct messages: the interface alone tells
	end()
	if s := look(); s != "" {
		t.Errorf("to a place nobody proved: %s", s)
	}
	again := func() {
		t.Helper()
		if code, m := e.ask(t, alice, "PUT", "/v1/me/keys/"+key, map[string]any{"sign_in": e.signed(t, alice), "account": "same"}); code != 200 {
			t.Fatalf("anew: %d %v", code, m)
		}
	}
	again()
	e.exec(t, `INSERT INTO connection_places (agent, system, channel, confirmed_by, confirmed_at) VALUES ('sorter', 'stub', 'dm-alice', $1, now())`, e.alice)
	end()
	s := look()
	if !strings.HasPrefix(s, "dm-alice: **second, sorter**: Tracker does not let your agent in any more.") || !strings.Contains(s, "/ui/?view=settings&part=integrations&system=tracker") {
		t.Errorf("told: %s", s)
	}
	if s := look(); s != "" {
		t.Errorf("again: %s", s)
	}
	// the service ends the whole sign-in in a few days
	again()
	e.exec(t, `UPDATE key_sign_ins SET ends_at = now() + interval '8 days'`)
	if s := look(); s != "" {
		t.Errorf("too early: %s", s)
	}
	e.exec(t, `UPDATE key_sign_ins SET ends_at = now() + interval '6 days'`)
	if s := look(); !strings.Contains(s, "ends soon") || look() != "" {
		t.Errorf("a few days before: %s", s)
	}
}

// The application of the organization is not let in: nobody signs in anew for that, and the agents go on when it is mended.
func TestSignInAppRefused(t *testing.T) {
	e := newSignedAgentEnv(t)
	alice := e.person(t, "alice")
	key := e.agreed(t, alice)
	e.exec(t, `UPDATE oauth_clients SET source = 'person'`)
	states := func() string {
		return e.one(t, `SELECT k.state || ' ' || c.state FROM system_keys k JOIN key_sign_ins i ON i.key_id = k.id JOIN oauth_clients c ON c.id = i.client WHERE k.id = $1`, key)
	}
	e.settled(t)
	e.at.EndTokens()
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail, k.FailWith = 401, "invalid_client" })
	for range 4 {
		if who := e.goes("sorter"); who != "" {
			t.Fatalf("reads as %q", who)
		}
		e.exec(t, `UPDATE key_sign_ins SET next_try_at = NULL`)
	}
	if got := states(); got != "ok refused" {
		t.Fatalf("the key and the application: %s", got)
	}
	// the mark forbids nothing: a sign-in still goes there, and says what is wrong
	code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "tracker"})
	if code != http.StatusCreated {
		t.Fatalf("begin: %d %v", code, m)
	}
	_ = hop(t, alice.Client, strings.Replace(hop(t, alice.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1))
	if _, m = e.ask(t, alice, "GET", "/v1/me/sign-ins/"+m["id"].(string), nil); m["state"] != "failed" || m["error"] != "app" {
		t.Fatalf("a sign-in: %v", m)
	}
	// the service lets it in again
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail, k.FailWith = 0, "" })
	if who := e.goes("sorter"); who != "anna" {
		t.Fatalf("mended: %q", who)
	}
	if got := states(); got != "ok ok" {
		t.Fatalf("mended: %s", got)
	}
	// one that was replaced is mended by nobody
	e.exec(t, `UPDATE oauth_clients SET current = false`)
	e.settled(t)
	e.at.EndTokens()
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail, k.FailWith = 401, "invalid_client" })
	if who := e.goes("sorter"); who != "" || states() != "refused refused" {
		t.Fatalf("replaced: %q, %s", who, states())
	}
}

// A server of somebody sends to the page of a service everybody knows.
func TestSignInForeignServer(t *testing.T) {
	e := newSignInEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.AuthURL = "https://mcp.linear.app/authorize" })
	code, m := e.ask(t, e.person(t, "alice"), "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"})
	if code != http.StatusConflict || m["code"] != "foreign_server" {
		t.Fatalf("%d %v", code, m)
	}
	if n := e.one(t, `SELECT count(*)::text FROM oauth_clients`); n != "0" || e.at.Calls("/register") != 0 {
		t.Errorf("it was introduced to: %s", n)
	}
}

// The secret of a registration is known to the masker and out of the reach of the operator.
func TestSignInClientSecret(t *testing.T) {
	e := newSignInEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Methods = []string{"client_secret_post"} })
	e.begin(t, e.person(t, "alice"))
	name := e.one(t, `SELECT values_name || '-secret' FROM oauth_clients`)
	e.reread(t)
	if !slices.ContainsFunc(e.live.Snapshot().LiteralRefs(), func(r secret.Ref) bool { return r.Path == name }) {
		t.Error("the masker does not know it")
	}
	if code, _ := rawCall(t, e.env, "DELETE", "/v1/secrets/"+name+"/value", "cli-token", nil); code != http.StatusUnprocessableEntity {
		t.Errorf("deleted by its name: %d", code)
	}
}
