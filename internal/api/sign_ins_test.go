package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/oauth/oauthtest"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// signInEnv is an organization with a system its people sign in to on the page of its service.
type signInEnv struct {
	keysEnv
	at     *oauthtest.Server
	system uuid.UUID
}

func newSignInEnv(t *testing.T) signInEnv {
	t.Helper()
	e := signInEnv{keysEnv: newKeysEnv(t), at: oauthtest.New(t, nil)}
	y := *e.live.Snapshot().Systems["tracker"]
	y.Name, y.Title, y.URL, y.Origin, y.Addresses, y.AnyTool = "issues", "Issues", e.at.System(), e.at.URL, []string{}, true
	y.Auth.Headers = y.Auth.Headers[:1]
	e.system = e.addOwn(t, tenant.DefaultOrg, &y, integration.KeysEach)
	how, _ := json.Marshal(map[string]any{"issuer": e.at.URL, "scopes": []string{"read"}})
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET sign_in = $1 WHERE id = $2`, how, e.system); err != nil {
		t.Fatal(err)
	}
	e.systems.PublicURL = e.env.srv.URL + "/"
	e.reread(t)
	return e
}

// person is a browser of somebody signed in to Charter.
type person struct {
	*http.Client
	name string
}

func (e signInEnv) person(t *testing.T, name string) person {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(e.env.srv.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: "charter_session", Value: e.people[name], Path: "/"}})
	return person{&http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, name}
}

func (e signInEnv) ask(t *testing.T, p person, method, path string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.env.srv.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Origin", e.env.srv.URL)
	req.Header.Set("X-Charter-Request", "1")
	resp, err := p.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "token-") || strings.Contains(string(raw), "right-") || strings.Contains(string(raw), "secret/") {
		t.Fatalf("%s %s shows a value: %s", method, path, raw)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

func (e signInEnv) begin(t *testing.T, p person) (id, page string) {
	t.Helper()
	code, m := e.ask(t, p, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues", "return_to": "/ui/talk?x=1"})
	if code != http.StatusCreated || m["host"] != strings.TrimPrefix(e.at.URL, "http://") {
		t.Fatalf("begin: %d %v", code, m)
	}
	return m["id"].(string), m["url"].(string)
}

// hop opens an address and gives where it sends.
func hop(t *testing.T, c *http.Client, at string) string {
	t.Helper()
	resp, err := c.Get(at)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	to := resp.Header.Get("Location")
	if to == "" {
		t.Fatalf("%s answered %s", at, resp.Status)
	}
	return to
}

func (e signInEnv) state(t *testing.T, id string) string {
	t.Helper()
	return e.one(t, `SELECT state FROM sign_ins WHERE id = $1`, id)
}

func (e signInEnv) values(t *testing.T, id string) string {
	t.Helper()
	return e.one(t, `SELECT count(*)::text FROM secret_values v JOIN sign_ins s ON v.name LIKE s.values_name || '-%' WHERE s.id = $1`, id)
}

func TestSignIn(t *testing.T) {
	e := newSignInEnv(t)
	alice := e.person(t, "alice")
	id, page := e.begin(t, alice)
	if code, m := e.ask(t, alice, "GET", "/v1/me/sign-ins/"+id, nil); code != 200 || m["state"] != "started" {
		t.Fatalf("begun: %d %v", code, m)
	}
	back := hop(t, alice.Client, page)
	if !strings.HasPrefix(back, "http://localhost:") {
		t.Fatalf("comes back to %s", back)
	}
	// localhost is another name than the one the session is of
	again := hop(t, alice.Client, back)
	if !strings.HasPrefix(again, e.env.srv.URL+"/v1/oauth/callback/") {
		t.Fatalf("then to %s", again)
	}
	if to := hop(t, alice.Client, again); to != "/ui/talk?sign_in="+id+"&x=1" {
		t.Fatalf("ends at %s", to)
	}
	code, m := e.ask(t, alice, "GET", "/v1/me/sign-ins/"+id, nil)
	if code != 200 || m["state"] != "ready" || m["renews"] != true || m["token_ends_at"] == nil {
		t.Fatalf("ready: %d %v", code, m)
	}
	if n := e.values(t, id); n != "2" {
		t.Fatalf("%s values are kept", n)
	}
	if code, _ := e.ask(t, e.person(t, "bob"), "GET", "/v1/me/sign-ins/"+id, nil); code != http.StatusGone {
		t.Errorf("another person sees it: %d", code)
	}
	// the second time the server knows Charter already
	_, _ = e.begin(t, e.person(t, "bob"))
	if n := e.at.Calls("/register"); n != 1 {
		t.Errorf("registered %d times", n)
	}
	if got := e.one(t, `SELECT count(*) || ' ' || min(target || ' ' || (actor_account = $1)::text) FROM audit_log WHERE action = 'sign_in.client'`, e.alice); got != "1 server:"+e.at.URL+" true" {
		t.Errorf("the registration in the audit log: %s", got)
	}
	// nothing of it is in the audit log
	if n := e.one(t, `SELECT count(*)::text FROM audit_log WHERE details::text ~ 'token-|right-|code-'`); n != "0" {
		t.Errorf("%s rows of the audit log hold a value", n)
	}
}

// What a browser brings counts only when everything about it is right, and until then the sign-in goes on.
func TestSignInAttacks(t *testing.T) {
	e := newSignInEnv(t)
	alice := e.person(t, "alice")
	come := func(p person, to string) string {
		t.Helper()
		return hop(t, p.Client, strings.Replace(to, "http://localhost:", "http://127.0.0.1:", 1))
	}
	with := func(at, k, v string) string {
		u, _ := url.Parse(at)
		q := u.Query()
		q.Set(k, v)
		u.RawQuery = q.Encode()
		return u.String()
	}
	id, page := e.begin(t, alice)
	back := hop(t, alice.Client, page)
	other := e.person(t, "alice") // another browser of the same person: a link with the code of an attacker is opened there
	for name, tc := range map[string]struct {
		who  person
		to   string
		want string
	}{
		"another person":         {e.person(t, "bob"), back, "other_browser"},
		"another browser":        {other, back, "other_browser"},
		"nobody":                 {person{Client: &http.Client{CheckRedirect: alice.CheckRedirect}}, back, "login_required"},
		"a state nobody has":     {alice, with(back, "state", "x"), "sign_in_expired"},
		"another server":         {alice, with(back, "iss", "https://login.example.com"), "server_changed"},
		"the address of another": {alice, strings.Replace(back, "/callback/", "/callback/0", 1), "server_changed"},
		"a parameter twice":      {alice, back + "&code=x", "wrong_address"},
		"nothing but the state":  {alice, with(strings.Replace(back, "code=", "c=", 1), "a", "b"), "wrong_address"},
	} {
		if to := come(tc.who, tc.to); to != "/ui/?sign_in_error="+tc.want {
			t.Errorf("%s: %s, want %s", name, to, tc.want)
		}
		if st := e.state(t, id); st != "started" {
			t.Fatalf("%s: the sign-in is %s", name, st)
		}
	}
	if n := e.at.Calls("/token"); n != 0 {
		t.Fatalf("the code left %d times", n)
	}

	// two at once: one goes on
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Go(func() {
			resp, err := alice.Get(strings.Replace(back, "http://localhost:", "http://127.0.0.1:", 1))
			if err == nil {
				got[i] = resp.Header.Get("Location")
				_ = resp.Body.Close()
			}
		})
	}
	wg.Wait()
	if all := strings.Join(got, " "); strings.Count(all, "sign_in="+id) != 1 || e.at.Calls("/token") != 1 {
		t.Fatalf("at once: %s, %d exchanges", all, e.at.Calls("/token"))
	}

	// a promise to name itself that is not kept
	e.at.Set(func(k *oauthtest.Knobs) { k.Forgets = true })
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE oauth_clients SET names_itself = true`); err != nil {
		t.Fatal(err)
	}
	_, page = e.begin(t, alice)
	if to := come(alice, hop(t, alice.Client, page)); to != "/ui/?sign_in_error=server_changed" {
		t.Errorf("no iss: %s", to)
	}
	e.at.Set(func(k *oauthtest.Knobs) { k.Forgets, k.NamesItself = false, true })

	// too late
	id, page = e.begin(t, alice)
	back = hop(t, alice.Client, page)
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE sign_ins SET expires_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if to := come(alice, back); to != "/ui/?sign_in_error=sign_in_expired" {
		t.Errorf("late: %s", to)
	}

	// the person said no, and the server failed
	for name, k := range map[string]func(*oauthtest.Knobs){"refused": func(k *oauthtest.Knobs) { k.Refuse = true }, "server": func(k *oauthtest.Knobs) { k.Refuse = false; k.Fail = 500 }} {
		e.at.Set(func(k *oauthtest.Knobs) { k.Fail = 0 })
		e.at.Set(k)
		id, page = e.begin(t, alice)
		if to := come(alice, hop(t, alice.Client, page)); !strings.Contains(to, "sign_in="+id) {
			t.Errorf("%s: %s", name, to)
		}
		if _, m := e.ask(t, alice, "GET", "/v1/me/sign-ins/"+id, nil); m["state"] != "failed" || m["error"] != name || e.values(t, id) != "0" {
			t.Errorf("%s: %v", name, m)
		}
	}
	e.at.Set(func(k *oauthtest.Knobs) { k.Fail, k.Refuse = 0, false })

	// the token address changed though the server is the same: the rights of those who signed in do not go there
	e.at.Set(func(k *oauthtest.Knobs) { k.TokenURL = "https://token.example.com/t" })
	if code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"}); code != http.StatusConflict || m["code"] != "server_changed" {
		t.Errorf("another token address: %d %v", code, m)
	}
	e.at.Set(func(k *oauthtest.Knobs) { k.TokenURL, k.Servers = "", []string{"https://login.example.com"} })
	if code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"}); code != http.StatusConflict || m["code"] != "server_changed" {
		t.Errorf("another server: %d %v", code, m)
	}
}

// An address the system names is no address a person allowed: only that of the system is.
func TestSignInPrivateAddress(t *testing.T) {
	e := newSignInEnv(t)
	inside := oauthtest.New(t, nil)
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE org_systems SET sign_in = jsonb_build_object('issuer', $1::text)`, inside.URL); err != nil {
		t.Fatal(err)
	}
	e.reread(t)
	e.at.Set(func(k *oauthtest.Knobs) { k.Servers = []string{inside.URL} })
	code, m := e.ask(t, e.person(t, "alice"), "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"})
	if code != http.StatusConflict || m["code"] != "address_closed" || inside.Calls("/.well-known/oauth-authorization-server") != 0 {
		t.Fatalf("%d %v", code, m)
	}
}

func TestSignInPasted(t *testing.T) {
	e := newSignInEnv(t)
	e.systems.PublicURL = "http://charter.local:8080/"
	alice := e.person(t, "alice")
	code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"})
	if code != http.StatusCreated || m["paste"] != true {
		t.Fatalf("begin: %d %v", code, m)
	}
	id := m["id"].(string)
	back := hop(t, alice.Client, m["url"].(string))
	if !strings.HasPrefix(back, "http://localhost:47813/v1/oauth/callback/") {
		t.Fatalf("stops at %s", back)
	}
	second, _ := e.begin(t, alice)
	at := "/v1/me/sign-ins/" + id + "/return"
	for name, tc := range map[string]struct{ path, address, want string }{
		"nothing":            {at, "", "wrong_address"},
		"the code alone":     {at, "code-1", "wrong_address"},
		"another host":       {at, strings.Replace(back, "localhost:47813", "evil.example.com", 1), "wrong_address"},
		"a user name":        {at, strings.Replace(back, "localhost:47813", "localhost:47813@evil.example.com", 1), "wrong_address"},
		"half of it":         {at, back[:strings.Index(back, "?")], "wrong_address"},
		"of another sign-in": {"/v1/me/sign-ins/" + second + "/return", back, "other_browser"},
	} {
		if code, m := e.ask(t, alice, "POST", tc.path, map[string]any{"address": tc.address}); code < 400 || m["code"] != tc.want {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
	if code, m := e.ask(t, e.person(t, "bob"), "POST", at, map[string]any{"address": back}); code != http.StatusForbidden || e.state(t, id) != "started" {
		t.Errorf("another person: %d %v", code, m)
	}
	if code, m := e.ask(t, alice, "POST", at, map[string]any{"address": " " + strings.TrimPrefix(back, "http://") + "\n"}); code != 200 || m["state"] != "ready" {
		t.Fatalf("pasted as Safari shows it: %d %v", code, m)
	}
	if code, m := e.ask(t, alice, "POST", at, map[string]any{"address": back}); code < 400 {
		t.Errorf("twice: %d %v", code, m)
	}
}

func TestSignInRegistrations(t *testing.T) {
	e := newSignInEnv(t)
	alice := e.person(t, "alice")
	e.begin(t, alice)
	// another address of Charter needs another registration, and the one before stays
	e.systems.PublicURL = "https://charter.example.com/"
	code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"})
	if code != http.StatusCreated || !strings.Contains(m["url"].(string), url.QueryEscape("https://charter.example.com/v1/oauth/callback/")) {
		t.Fatalf("another address: %d %v", code, m)
	}
	if got := e.one(t, `SELECT string_agg(current::text, ' ' ORDER BY made_at) FROM oauth_clients`); got != "false true" {
		t.Errorf("registrations: %s", got)
	}
	// they are of the organization
	acme := uuid.New()
	var n int
	if err := e.pool.QueryRow(testdb.Ctx(t, acme), `SELECT (SELECT count(*) FROM oauth_clients) + (SELECT count(*) FROM sign_ins)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("another organization sees %d, %v", n, err)
	}
	// the cleaning takes what is over and leaves the rest
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE oauth_clients SET made_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE sign_ins SET expires_at = now() - interval '2 hours' WHERE client IN (SELECT id FROM oauth_clients WHERE NOT current)`); err != nil {
		t.Fatal(err)
	}
	if err := e.systems.SweepSignIns(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.one(t, `SELECT string_agg(current::text, ' ') FROM oauth_clients`); got != "true" {
		t.Errorf("after the cleaning: %s", got)
	}
	// a server that registers nobody
	e.systems.PublicURL = e.env.srv.URL + "/"
	e.at.Set(func(k *oauthtest.Knobs) { k.NoRegistration = true })
	if code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "issues"}); code != http.StatusConflict || m["code"] != "app_needed" {
		t.Errorf("no registration: %d %v", code, m)
	}
	// a system of the file has keys only
	if code, m := e.ask(t, alice, "POST", "/v1/me/sign-ins", map[string]any{"system": "tracker"}); code != http.StatusUnprocessableEntity || m["code"] != "no_sign_in" {
		t.Errorf("of the file: %d %v", code, m)
	}
}
