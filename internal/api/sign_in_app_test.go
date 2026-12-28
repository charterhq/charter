package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/oauth/oauthtest"
	"github.com/charterhq/charter/internal/tenant"
)

const orgSystems = "/v1/organization/systems"

// newAppEnv is a service that registers nobody, and alice, who administers the organization.
func newAppEnv(t *testing.T) signInEnv {
	t.Helper()
	e := newSignedAgentEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.NoRegistration, k.Methods = true, []string{"client_secret_basic"} })
	e.exec(t, `UPDATE organization_members SET role = 'admin' WHERE account_id = $1`, e.alice)
	return e
}

func (e signInEnv) form(t *testing.T, p person) map[string]any {
	t.Helper()
	code, m := e.ask(t, p, "GET", orgSystems+"/tracker/sign-in-app", nil)
	if code != 200 {
		t.Fatalf("the form: %d %v", code, m)
	}
	return m
}

// byApp signs an administrator in by an application and says how it ended.
func (e signInEnv) byApp(t *testing.T, p person, app map[string]any) (id string, ended map[string]any) {
	t.Helper()
	code, m := e.ask(t, p, "POST", orgSystems+"/tracker/sign-in", map[string]any{"app": app})
	if code != http.StatusCreated {
		t.Fatalf("begin by the application: %d %v", code, m)
	}
	_ = hop(t, p.Client, strings.Replace(hop(t, p.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1))
	id = m["id"].(string)
	_, ended = e.ask(t, p, "GET", "/v1/me/sign-ins/"+id, nil)
	return id, ended
}

func (e signInEnv) clients(t *testing.T) string {
	t.Helper()
	return e.one(t, `SELECT coalesce(string_agg(state || CASE WHEN current THEN '*' ELSE '' END, ' ' ORDER BY made_at), '') FROM oauth_clients`)
}

func TestSignInApp(t *testing.T) {
	e := newAppEnv(t)
	alice, bob := e.person(t, "alice"), e.person(t, "bob")
	if code, m := e.ask(t, bob, "POST", "/v1/me/sign-ins", map[string]any{"system": "tracker"}); code != http.StatusConflict || m["code"] != "app_needed" {
		t.Fatalf("without an application: %d %v", code, m)
	}
	f := e.form(t, alice)
	back, _ := f["callback"].(string)
	if f["app"] != nil || f["secret"] != "required" || f["token_host"] != strings.TrimPrefix(e.at.URL, "http://") || !strings.HasPrefix(back, "http://localhost:") {
		t.Fatalf("the form: %v", f)
	}
	app, secret := e.at.MakeApp(back)
	for what, body := range map[string]map[string]any{"client_id": {"client_id": "a b", "client_secret": secret}, "client_secret": {"client_id": app}} {
		if code, m := e.ask(t, alice, "POST", orgSystems+"/tracker/sign-in", map[string]any{"app": body}); code != http.StatusUnprocessableEntity || m["field"] != what {
			t.Errorf("a wrong %s: %d %v", what, code, m)
		}
	}
	if code, _ := e.ask(t, bob, "POST", orgSystems+"/tracker/sign-in", map[string]any{"app": map[string]any{"client_id": app, "client_secret": secret}}); code != http.StatusForbidden {
		t.Errorf("no administrator: %d", code)
	}
	// a wrong secret changes nothing, and says so
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app, "client_secret": "secret/other"}); m["state"] != "failed" || m["error"] != "app" {
		t.Fatalf("a wrong secret: %v", m)
	}
	if got := e.clients(t); got != "new" {
		t.Fatalf("a wrong secret: %s", got)
	}
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app, "client_secret": secret}); m["state"] != "ready" {
		t.Fatalf("by the application: %v", m)
	}
	if got := e.clients(t); got != "new ok*" {
		t.Fatalf("proved: %s", got)
	}
	// others only sign in
	if code, m := e.ask(t, bob, "POST", "/v1/me/keys", map[string]any{"system": "tracker", "sign_in": e.signed(t, bob), "account": "other", "name": "Bob"}); code != 200 {
		t.Fatalf("bob: %d %v", code, m)
	}
	now, _ := e.form(t, alice)["app"].(map[string]any)
	if now["state"] != "ok" || now["people"] != float64(1) || now["entered_by"] == "" {
		t.Fatalf("what there is: %v", now)
	}
	if n := e.at.Calls("/register"); n != 0 {
		t.Errorf("introduced itself %d times", n)
	}
	// neither the log nor the audit has the data of it
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE details::text LIKE '%secret/%' OR details::text LIKE '%app-%'`); n != "0" {
		t.Errorf("the audit log has %s", n)
	}
	if got := e.one(t, `SELECT string_agg(details ->> 'app', ' ') FROM audit_log WHERE action = 'sign_in.client'`); got != "entered" {
		t.Errorf("in the audit log: %s", got)
	}
	// another organization has none
	var n int
	if err := e.pool.QueryRow(tenant.With(t.Context(), uuid.New()), `SELECT count(*) FROM oauth_clients`).Scan(&n); err != nil || n != 0 {
		t.Errorf("another organization sees %d %v", n, err)
	}
}

func TestSignInAppReplaced(t *testing.T) {
	e := newAppEnv(t)
	alice := e.person(t, "alice")
	back := e.form(t, alice)["callback"].(string)
	app, secret := e.at.MakeApp(back)
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app, "client_secret": secret}); m["state"] != "ready" {
		t.Fatalf("first: %v", m)
	}
	key := e.agreed(t, alice)
	client := func() string {
		return e.one(t, `SELECT c.state || CASE WHEN c.current THEN '*' ELSE '' END FROM key_sign_ins i JOIN oauth_clients c ON c.id = i.client WHERE i.key_id = $1`, key)
	}

	// the secret is changed at the service: the agents wait, and go on with the new one without anybody signing in anew
	next := e.at.NewSecret(app)
	e.settled(t)
	e.at.EndTokens()
	if who := e.goes("sorter"); who != "" || client() != "refused*" {
		t.Fatalf("the secret is another: %q, %s", who, client())
	}
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app, "client_secret": next}); m["state"] != "ready" {
		t.Fatalf("the new secret: %v", m)
	}
	if who := e.goes("sorter"); who != "anna" || client() != "ok*" {
		t.Fatalf("with the new secret: %q, %s", who, client())
	}

	// Charter moves: the same application has to know the address, and nothing is entered again
	e.systems.PublicURL = strings.Replace(e.env.srv.URL, "127.0.0.1", "localhost", 1) + "/charter/"
	if code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "tracker"}); code != http.StatusConflict || m["code"] != "app_address" {
		t.Fatalf("another address: %d %v", code, m)
	}
	f := e.form(t, alice)
	if now, _ := f["app"].(map[string]any); now["state"] != "address" {
		t.Fatalf("another address: %v", f)
	}
	e.at.Knows(app, f["callback"].(string))
	if code, m := e.ask(t, alice, "POST", orgSystems+"/tracker/sign-in", map[string]any{"app": map[string]any{"same": true}}); code != http.StatusCreated {
		t.Fatalf("the same one: %d %v", code, m)
	}
	e.systems.PublicURL = e.env.srv.URL + "/"

	// another application: whoever signed in by the first one stays with it
	app2, secret2 := e.at.MakeApp(back)
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app2, "client_secret": secret2}); m["state"] != "ready" {
		t.Fatalf("another application: %v", m)
	}
	e.settled(t)
	e.at.EndTokens()
	if who := e.goes("sorter"); who != "anna" || client() != "ok" {
		t.Fatalf("by the one before: %q, %s", who, client())
	}
	if got := e.one(t, `SELECT string_agg(concat(details ->> 'app', '/', details ->> 'same_client', '/', details ->> 'people'), ' ' ORDER BY id) FROM audit_log WHERE action = 'sign_in.client'`); got != "entered// replaced/true/1 replaced/false/1" {
		t.Errorf("in the audit log: %s", got)
	}
}

// A person who is no administrator any more when they come back changes nothing.
func TestSignInAppOfNobody(t *testing.T) {
	e := newAppEnv(t)
	alice := e.person(t, "alice")
	app, secret := e.at.MakeApp(e.form(t, alice)["callback"].(string))
	code, m := e.ask(t, alice, "POST", orgSystems+"/tracker/sign-in", map[string]any{"app": map[string]any{"client_id": app, "client_secret": secret}})
	if code != http.StatusCreated {
		t.Fatalf("begin: %d %v", code, m)
	}
	e.exec(t, `UPDATE organization_members SET role = 'member' WHERE account_id = $1`, e.alice)
	_ = hop(t, alice.Client, strings.Replace(hop(t, alice.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1))
	if _, st := e.ask(t, alice, "GET", "/v1/me/sign-ins/"+m["id"].(string), nil); st["state"] != "failed" || st["error"] != "not_admin" {
		t.Fatalf("came back: %v", st)
	}
	if got := e.clients(t); got != "new" {
		t.Errorf("the application is %s", got)
	}
}

// A server that is being added: the application is entered before there is a system.
func TestAddSystemByApp(t *testing.T) {
	e := newAppEnv(t)
	e.exec(t, `DELETE FROM org_systems`)
	e.reread(t)
	alice := e.person(t, "alice")
	body := map[string]any{"name": "desk", "title": "Desk", "url": e.at.System(), "auth": map[string]any{"type": "header"}, "allow_private": true}
	code, f := e.ask(t, alice, "POST", orgSystems+"/sign-in-app", body)
	if code != 200 || f["app"] != nil {
		t.Fatalf("the form: %d %v", code, f)
	}
	app, secret := e.at.MakeApp(f["callback"].(string))
	body["app"] = map[string]any{"client_id": app, "client_secret": secret}
	code, m := e.ask(t, alice, "POST", orgSystems+"/sign-in", body)
	if code != http.StatusCreated {
		t.Fatalf("begin: %d %v", code, m)
	}
	_ = hop(t, alice.Client, strings.Replace(hop(t, alice.Client, m["url"].(string)), "http://localhost:", "http://127.0.0.1:", 1))
	delete(body, "app")
	body["sign_in"] = m["id"]
	if code, m = e.ask(t, alice, "POST", orgSystems+"/check", body); code != 200 {
		t.Fatalf("check: %d %v", code, m)
	}
	body["digest"], body["keys"] = m["digest"], "each"
	if code, m = e.ask(t, alice, "POST", orgSystems, body); code != http.StatusCreated {
		t.Fatalf("add: %d %v", code, m)
	}
	if code, m = e.ask(t, e.person(t, "bob"), "POST", "/v1/me/sign-ins", map[string]any{"system": "desk"}); code != http.StatusCreated {
		t.Fatalf("bob: %d %v", code, m)
	}
	// it goes with the last system of its service, its secret too
	e.exec(t, `INSERT INTO org_systems (org_id, name, spec, keys, proof, added_by, sign_in) SELECT org_id, 'desk-two', jsonb_set(spec, '{name}', '"desk-two"'), keys, proof, added_by, sign_in FROM org_systems WHERE name = 'desk'`)
	e.reread(t)
	if code, _ = e.ask(t, alice, "DELETE", orgSystems+"/desk", nil); code != http.StatusNoContent || e.clients(t) != "ok*" {
		t.Fatalf("one of two is removed: %d, %q", code, e.clients(t))
	}
	if code, _ = e.ask(t, alice, "DELETE", orgSystems+"/desk-two", nil); code != http.StatusNoContent || e.clients(t) != "" {
		t.Fatalf("the last one is removed: %d, %q", code, e.clients(t))
	}
	if n := e.one(t, `SELECT count(*)::text FROM secret_values WHERE name LIKE 'oac-%'`); n != "0" {
		t.Errorf("%s secrets of applications stay", n)
	}
}

// What was entered and never came to a system goes in a day.
func TestSignInAppLeft(t *testing.T) {
	e := newAppEnv(t)
	alice := e.person(t, "alice")
	app, secret := e.at.MakeApp(e.form(t, alice)["callback"].(string))
	if _, m := e.byApp(t, alice, map[string]any{"client_id": app, "client_secret": secret}); m["state"] != "ready" {
		t.Fatalf("by the application: %v", m)
	}
	e.exec(t, `UPDATE oauth_clients SET made_at = now() - interval '2 days'`)
	e.exec(t, `DELETE FROM sign_ins`)
	e.exec(t, `DELETE FROM system_keys`)
	if err := e.systems.SweepSignIns(tenant.Background()); err != nil || e.clients(t) != "ok*" {
		t.Fatalf("with the system: %s %v", e.clients(t), err)
	}
	e.exec(t, `DELETE FROM org_systems`)
	if err := e.systems.SweepSignIns(tenant.Background()); err != nil || e.clients(t) != "" {
		t.Fatalf("without it: %s %v", e.clients(t), err)
	}
}

// The code of one person put into the sign-in of another is no good, though the service does not look at the verifier.
func TestSignInCodeOfAnother(t *testing.T) {
	e := newAppEnv(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Under, k.Lax = true, true })
	entry := &catalog.Entry{SignIn: &catalog.SignIn{Issuer: e.at.URL, As: catalog.AsApp, Returns: catalog.ReturnsHTTPS}}
	e.systems.Catalog = func(string) (*catalog.Entry, error) { return entry, nil }
	alice, bob := e.person(t, "alice"), e.person(t, "bob")
	f := e.form(t, alice)
	back, _ := f["callback"].(string)
	if !strings.HasPrefix(back, "https://localhost:47813/v1/oauth/callback/") || f["paste"] != true {
		t.Fatalf("the form: %v", f)
	}
	app, secret := e.at.MakeApp(back)
	// stops takes a person to the page and gives the address the browser stopped at
	stops := func(p person, path string, body map[string]any) (id string, at *url.URL) {
		t.Helper()
		code, m := e.ask(t, p, "POST", path, body)
		if code != http.StatusCreated || m["paste"] != true {
			t.Fatalf("begin: %d %v", code, m)
		}
		at, _ = url.Parse(hop(t, p.Client, m["url"].(string)))
		return m["id"].(string), at
	}
	paste := func(p person, id string, at *url.URL) (int, map[string]any) {
		return e.ask(t, p, "POST", "/v1/me/sign-ins/"+id+"/return", map[string]any{"address": at.String()})
	}
	id, at := stops(alice, orgSystems+"/tracker/sign-in", map[string]any{"app": map[string]any{"client_id": app, "client_secret": secret}})
	if code, m := paste(alice, id, at); code != 200 || m["state"] != "ready" {
		t.Fatalf("the application: %d %v", code, m)
	}
	swapped := func() (int, map[string]any) {
		_, victim := stops(alice, "/v1/me/sign-ins", map[string]any{"system": "tracker"})
		id, own := stops(bob, "/v1/me/sign-ins", map[string]any{"system": "tracker"})
		q := own.Query()
		q.Set("code", victim.Query().Get("code"))
		own.RawQuery = q.Encode()
		return paste(bob, id, own)
	}
	if code, m := swapped(); code != 200 || m["state"] != "ready" {
		t.Fatalf("with one address for all this is what happens: %d %v", code, m)
	}
	entry.SignIn.OwnReturn = true
	if code, m := swapped(); code != 200 || m["state"] != "failed" {
		t.Fatalf("the code of another: %d %v", code, m)
	}
	id, at = stops(bob, "/v1/me/sign-ins", map[string]any{"system": "tracker"})
	if !strings.HasSuffix(at.Path, "/"+id) {
		t.Fatalf("no address of its own: %s", at.Path)
	}
	if code, m := paste(bob, id, at); code != 200 || m["state"] != "ready" {
		t.Fatalf("his own: %d %v", code, m)
	}
	// the browser comes by itself where Charter is https; here by the other name of this computer
	entry.SignIn.Returns = ""
	e.at.Knows(app, strings.Replace(e.form(t, alice)["callback"].(string), "https://", "http://", 1))
	if _, m := e.byApp(t, alice, map[string]any{"same": true}); m["state"] != "ready" {
		t.Fatalf("by itself: %v", m)
	}
}
