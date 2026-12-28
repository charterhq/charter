package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/oauth/oauthtest"
	"github.com/charterhq/charter/internal/tenant"
)

func newRevokeEnv(t *testing.T) signInEnv {
	t.Helper()
	e := newSignedAgentEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Revokes = true })
	return e
}

func (e signInEnv) keyOf(t *testing.T, p person, name string) string {
	t.Helper()
	code, m := e.ask(t, p, "POST", "/v1/me/keys", map[string]any{"system": "tracker", "sign_in": e.signed(t, p), "account": "other", "name": name})
	if code != 200 {
		t.Fatalf("%s: %d %v", name, code, m)
	}
	return e.one(t, `SELECT id::text FROM system_keys WHERE name = $1`, name)
}

func (e signInEnv) livingComesTo(t *testing.T, want int) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); e.at.Living() != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d sign-ins live at the service, want %d", e.at.Living(), want)
		}
	}
}

func TestSignInRevoked(t *testing.T) {
	e := newRevokeEnv(t)
	alice := e.person(t, "alice")
	one, two := e.keyOf(t, alice, "One"), e.keyOf(t, alice, "Two")
	// the service may end both at once: with another one here it is not asked
	if code, m := e.ask(t, alice, "DELETE", "/v1/me/keys/"+one, nil); code != 200 || m["service"] != "kept" || len(e.at.Taken()) != 0 {
		t.Fatalf("one of two: %d %v", code, m)
	}
	code, m := e.ask(t, alice, "DELETE", "/v1/me/keys/"+two, nil)
	if code != 200 || m["service"] != "ended" || m["host"] != strings.TrimPrefix(e.at.URL, "http://") {
		t.Fatalf("the last one: %d %v", code, m)
	}
	took := e.at.Taken()
	if len(took) != 1 || !strings.HasPrefix(took[0].Get("token"), "right-") || took[0].Get("token_type_hint") != "refresh_token" || took[0].Get("client_id") == "" {
		t.Fatalf("asked with %v", took)
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values v JOIN sign_ins i ON v.name LIKE i.values_name || '-%'`); n != "0" {
		t.Errorf("%s values stay", n)
	}
	if got := e.one(t, `SELECT string_agg(details ->> 'service', ' ' ORDER BY id) FROM audit_log WHERE action = 'sign_in.revoked'`); got != "kept ended" {
		t.Errorf("in the audit log: %s", got)
	}

	// a service that does not agree: the key is gone from here all the same
	e.at.Set(func(k *oauthtest.Knobs) { k.RevokeFail = 503 })
	if code, m = e.ask(t, alice, "DELETE", "/v1/me/keys/"+e.keyOf(t, alice, "Three"), nil); code != 200 || m["service"] != "unknown" {
		t.Fatalf("a service that is down: %d %v", code, m)
	}
	if n := e.one(t, `SELECT count(*)::text FROM system_keys WHERE name = 'Three'`); n != "0" {
		t.Errorf("%s keys stay", n)
	}
}

// Whoever takes the key away, the service hears of it.
func TestSignInRevokedByOthers(t *testing.T) {
	e := newRevokeEnv(t)
	alice, bob := e.person(t, "alice"), e.person(t, "bob")
	e.exec(t, `UPDATE organization_members SET role = 'admin' WHERE account_id = $1`, e.alice)
	key := e.keyOf(t, bob, "Of Bob")
	if code, m := e.ask(t, alice, "DELETE", "/v1/organization/keys/"+key, nil); code != http.StatusNoContent {
		t.Fatalf("an administrator: %d %v", code, m)
	}
	e.livingComesTo(t, 0)
	e.keyOf(t, bob, "Of Bob again")
	id := e.one(t, `SELECT account_id::text FROM system_keys WHERE name = 'Of Bob again'`)
	if code, m := e.ask(t, alice, "DELETE", "/v1/organization/members/"+id, nil); code != http.StatusNoContent {
		t.Fatalf("a person who leaves: %d %v", code, m)
	}
	e.livingComesTo(t, 0)
	e.keyOf(t, alice, "Of Alice")
	if code, m := e.ask(t, alice, "DELETE", orgSystems+"/tracker", nil); code != http.StatusNoContent {
		t.Fatalf("the system: %d %v", code, m)
	}
	e.livingComesTo(t, 0)
}

// A key erased while it is renewed: what the service gave meanwhile ends too.
func TestSignInRevokedMidway(t *testing.T) {
	e := newRevokeEnv(t)
	alice := e.person(t, "alice")
	key := e.keyOf(t, alice, "One")
	e.at.Set(func(k *oauthtest.Knobs) { k.OneTime, k.Slow = true, 700*time.Millisecond })
	e.exec(t, `UPDATE key_sign_ins SET expires_at = now() - interval '1 second', renewed_at = now() - interval '1 hour'`)
	done := make(chan error, 1)
	go func() {
		_, err := e.anotherCore().Token(tenant.With(t.Context(), tenant.DefaultOrg), key, 0)
		done <- err
	}()
	was := e.at.Calls("/token")
	for end := time.Now().Add(5 * time.Second); e.at.Calls("/token") == was && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if code, m := e.ask(t, alice, "DELETE", "/v1/me/keys/"+key, nil); code != 200 {
		t.Fatalf("erased: %d %v", code, m)
	}
	if err := <-done; err == nil {
		t.Error("a token of a key that is gone")
	}
	e.livingComesTo(t, 0)
}

// A sign-in that became no key does not live on at the service.
func TestSignInLeftRevoked(t *testing.T) {
	e := newRevokeEnv(t)
	e.signed(t, e.person(t, "alice"))
	if err := e.systems.SweepSignIns(tenant.Background()); err != nil || e.at.Living() != 1 {
		t.Fatalf("while it waits: %d %v", e.at.Living(), err)
	}
	e.exec(t, `UPDATE sign_ins SET expires_at = now() - interval '1 minute'`)
	if err := e.systems.SweepSignIns(tenant.Background()); err != nil || e.at.Living() != 0 {
		t.Fatalf("after its time: %d %v", e.at.Living(), err)
	}
}

// A service with a way of its own: the token of now, and no word of the application.
func TestSignInRevokedItsWay(t *testing.T) {
	e := newRevokeEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Revokes, k.Methods = false, []string{"client_secret_post"} })
	e.systems.Catalog = func(string) (*catalog.Entry, error) {
		return &catalog.Entry{SignIn: &catalog.SignIn{Issuer: e.at.URL, As: catalog.AsSelf, Revoke: e.at.URL + "/revoke", Disconnect: "https://tracker.example.com/apps"}}, nil
	}
	alice := e.person(t, "alice")
	code, m := e.ask(t, alice, "DELETE", "/v1/me/keys/"+e.keyOf(t, alice, "One"), nil)
	if code != 200 || m["service"] != "ended" || m["disconnect"] != "https://tracker.example.com/apps" {
		t.Fatalf("%d %v", code, m)
	}
	if took := e.at.Taken(); len(took) != 1 || len(took[0]) != 1 || !strings.HasPrefix(took[0].Get("token"), "token-") {
		t.Fatalf("asked with %v", took)
	}
}

func TestSignInShowsWhoComes(t *testing.T) {
	e := newSignInEnv(t)
	e.begin(t, e.person(t, "alice"))
	if e.at.Logo != oauth.Logo {
		t.Errorf("the picture: %q", e.at.Logo)
	}
	// a service that wants none is not lost for it
	e.at.Set(func(k *oauthtest.Knobs) { k.NoLogo = true })
	e.exec(t, `DELETE FROM sign_ins`)
	e.exec(t, `DELETE FROM oauth_clients`)
	e.begin(t, e.person(t, "alice"))
	if n := e.one(t, `SELECT count(*)::text FROM oauth_clients`); n != "1" || e.at.Logo != "" {
		t.Errorf("without a picture: %s, %q", n, e.at.Logo)
	}
}

var _ = uuid.Nil
