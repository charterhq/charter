package api_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// idp is a fake OpenID Connect provider: it logs in whoever the test names, with no login page.
type idp struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	user   string
	groups map[string][]string
	subs   map[string]string // sub of a user when not sub-<user>: a person renamed at the provider
	codes  map[string]grant
	refuse bool // refresh tokens are refused (the person was blocked)
}

type grant struct{ user, nonce, challenge string }

func newIDP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{key: key, groups: map[string][]string{}, subs: map[string]string{}, codes: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		u := p.srv.URL
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": u, "authorization_endpoint": u + "/auth", "token_endpoint": u + "/token",
			"jwks_uri": u + "/jwks", "end_session_endpoint": u + "/logout", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "charter" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		code := uuid.NewString()
		p.codes[code] = grant{user: p.user, nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		if id != "charter" || secret != "s3cret" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		var user, nonce string
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			g, ok := p.codes[r.PostForm.Get("code")]
			delete(p.codes, r.PostForm.Get("code"))
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			user, nonce = g.user, g.nonce
		case "refresh_token":
			if p.refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			user = strings.TrimPrefix(r.PostForm.Get("refresh_token"), "rt-")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 300,
			"refresh_token": "rt-" + user, "id_token": p.idToken(t, user, nonce)})
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *idp) idToken(t *testing.T, user, nonce string) string {
	groups := []string{}
	for _, g := range p.groups[user] {
		groups = append(groups, "/"+g) // Keycloak with full paths
	}
	sub := "sub-" + user
	if s, ok := p.subs[user]; ok {
		sub = s
	}
	c := map[string]any{"iss": p.srv.URL, "sub": sub, "aud": "charter", "exp": time.Now().Add(5 * time.Minute).Unix(),
		"iat": time.Now().Unix(), "preferred_username": user, "name": strings.ToUpper(user), "email": user + "@example.com", "groups": groups}
	if nonce != "" {
		c["nonce"] = nonce
	}
	b, _ := json.Marshal(c)
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: p.key, KeyID: "k1"}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	jws, err := sig.Sign(b)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := jws.CompactSerialize()
	return raw
}

// withOIDC serves the API of e with people logging in through p.
func withOIDC(t *testing.T, e env, p *idp) env {
	t.Helper()
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	s := &api.Server{Pool: e.s.Pool, Engine: e.s.Engine, Tokens: e.s.Tokens, Formats: e.s.Formats, Platform: e.s.Platform,
		PlatformGroup: "charter-platform", Log: slog.Default(),
		OIDC: &api.OIDC{Issuer: p.srv.URL, ClientID: "charter", ClientSecret: "s3cret", RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(s.StopStreams)
	e.srv, e.s = srv, s
	return e
}

// browser is a person's browser: it keeps the cookies.
type browser struct {
	c   *http.Client
	e   env
	hop []string // where the last login went
}

func login(t *testing.T, e env, p *idp, user, returnTo string) *browser {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	b := &browser{e: e}
	b.c = &http.Client{Jar: jar, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		b.hop = append(b.hop, r.URL.String())
		return nil
	}}
	p.mu.Lock()
	p.user = user
	p.mu.Unlock()
	resp, err := b.c.Get(e.srv.URL + "/v1/auth/login?return_to=" + url.QueryEscape(returnTo))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return b
}

// do sends a request with the cookie; ui adds what the UI sends against CSRF.
func (b *browser) do(t *testing.T, method, path string, body any, ui bool) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.e.srv.URL+path, rd)
	if ui {
		req.Header.Set("Origin", b.e.srv.URL)
		req.Header.Set("X-Charter-Request", "1")
	}
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestOIDCLogin(t *testing.T) {
	p := newIDP(t)
	p.groups["jane.doe"] = []string{"agent-builders"}
	p.groups["pat.lee"] = []string{"charter-platform"}
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)

	jane := login(t, e, p, "jane.doe", "/ui/drafts")
	if last := jane.hop[len(jane.hop)-1]; last != e.srv.URL+"/ui/drafts" {
		t.Fatalf("login ends at %s", last)
	}
	code, me := jane.do(t, "GET", "/v1/me", nil, false)
	acct, _ := me["account"].(map[string]any)
	if code != http.StatusOK || me["person"] != "jane.doe" || me["kind"] != "person" || me["platform"] != false || me["publisher"] != nil ||
		acct["name"] != "JANE.DOE" || acct["username"] != "jane.doe" || acct["email"] != "jane.doe@example.com" || acct["id"] == "" || len(me["groups"].([]any)) != 1 || me["groups"].([]any)[0] != "agent-builders" {
		t.Fatalf("me: %d %v", code, me)
	}
	if me["version"] != "dev" { // anyone signed in sees what the installation runs
		t.Fatalf("version: %v", me["version"])
	}
	var stored string
	_ = e.pool.QueryRow(tenant.Background(), `SELECT id FROM sessions WHERE person = 'jane.doe'`).Scan(&stored)
	for _, c := range jane.c.Jar.Cookies(mustURL(e.srv.URL)) {
		if c.Value == stored {
			t.Fatal("the database keeps the cookie value itself")
		}
	}

	// the platform comes from the group
	if _, me := login(t, e, p, "pat.lee", "/").do(t, "GET", "/v1/me", nil, false); me["platform"] != true {
		t.Fatalf("pat: %v", me)
	}
	// bearer tokens still work and are systems
	if code, me := call(t, e, "GET", "/v1/me", "hook-token", nil); code != http.StatusOK || me["kind"] != "system" {
		t.Fatalf("bearer: %d %v", code, me)
	}
	// no cookie, no token
	if code, out := call(t, e, "GET", "/v1/me", "", nil); code != http.StatusUnauthorized || out["code"] != "login_required" {
		t.Fatalf("anonymous: %d %v", code, out)
	}

	// a change with the cookie must come from the UI
	obj := map[string]any{"connection": "platform", "title": "draft"}
	if code, out := jane.do(t, "POST", "/v1/agents/builder/objects", obj, false); code != http.StatusForbidden || out["code"] != "cross_site" {
		t.Fatalf("cross-site: %d %v", code, out)
	}
	code, created := jane.do(t, "POST", "/v1/agents/builder/objects", obj, true)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}

	// endpoints of drivers and pipelines trust the caller's word: not for people
	msg := map[string]any{"conversation": "c", "message_id": "m", "author": "someone.else", "text": "hi"}
	if code, out := jane.do(t, "POST", "/v1/conversations/builder/platform/requests", msg, true); code != http.StatusForbidden {
		t.Fatalf("converse as a person: %d %v", code, out)
	}
	// runs are cut to the agents of the person: jane owns none
	if code, out := jane.do(t, "GET", "/v1/runs", nil, false); code != http.StatusOK || len(out["runs"].([]any)) != 0 {
		t.Fatalf("runs as a person: %d %v", code, out)
	}

	// logout ends the session here and points at the provider's logout
	code, out := jane.do(t, "POST", "/v1/auth/logout", nil, true)
	if code != http.StatusOK || !strings.HasPrefix(out["logout_url"].(string), p.srv.URL+"/logout?") {
		t.Fatalf("logout: %d %v", code, out)
	}
	if code, _ := jane.do(t, "GET", "/v1/me", nil, false); code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", code)
	}
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

func TestOIDCLoginChecks(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)

	// return_to stays on this site
	for _, back := range []string{"//evil.example/x", "https://evil.example/", `/\evil.example`, "/\t/evil.example", "/\n/evil.example", "/ui/\x7f"} {
		b := login(t, e, p, "jane.doe", back)
		if last := b.hop[len(b.hop)-1]; last != e.srv.URL+"/ui/" {
			t.Fatalf("return_to %q ends at %s", back, last)
		}
	}

	// a state works once, and only in the browser that started the login
	jar, _ := cookiejar.New(nil)
	var callback string
	c := &http.Client{Jar: jar, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == "/v1/auth/callback" {
			callback = r.URL.String()
			return http.ErrUseLastResponse
		}
		return nil
	}}
	p.user = "jane.doe"
	resp, err := c.Get(e.srv.URL + "/v1/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	// the attacker hands the callback link to someone else's browser
	if resp, _ := http.Get(callback); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback in another browser: %d", resp.StatusCode)
	}
	for i, want := range []int{http.StatusFound, http.StatusBadRequest} {
		req, _ := http.NewRequest("GET", callback, nil)
		for _, ck := range jar.Cookies(mustURL(e.srv.URL + "/v1/auth/")) {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("callback %d: %d", i, resp.StatusCode)
		}
	}
	// a made-up state
	if resp, _ := http.Get(e.srv.URL + "/v1/auth/callback?code=x&state=nope"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown state: %d", resp.StatusCode)
	}

	// a person named like an API token would take the token's roles
	alice := login(t, e, p, "alice", "/")
	if code, _ := alice.do(t, "GET", "/v1/me", nil, false); code != http.StatusUnauthorized {
		t.Fatalf("person named like a token: %d", code)
	}

	// logout without a live session still ends the provider's session
	jar2, _ := cookiejar.New(nil)
	nobody := &browser{c: &http.Client{Jar: jar2}, e: e}
	if code, out := nobody.do(t, "POST", "/v1/auth/logout", nil, true); code != http.StatusOK || out["logout_url"] == nil {
		t.Fatalf("logout without a session: %d %v", code, out)
	}
	if code, _ := nobody.do(t, "POST", "/v1/auth/logout", nil, false); code != http.StatusForbidden {
		t.Fatalf("cross-site logout: %d", code)
	}
}

func TestOIDCGroupsRefresh(t *testing.T) {
	p := newIDP(t)
	p.groups["jane.doe"] = []string{"charter-platform"}
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	jane := login(t, e, p, "jane.doe", "/")
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["platform"] != true {
		t.Fatalf("before: %v", me)
	}
	stale := func() {
		if _, err := e.pool.Exec(tenant.Background(), `UPDATE sessions SET refreshed_at = now() - interval '1 hour'`); err != nil {
			t.Fatal(err)
		}
	}
	// the person left the group: the session takes that from the provider
	p.mu.Lock()
	p.groups["jane.doe"] = nil
	p.mu.Unlock()
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["platform"] != true {
		t.Fatalf("groups refreshed too early: %v", me)
	}
	stale()
	if _, me := jane.do(t, "GET", "/v1/me", nil, false); me["platform"] != false || len(me["groups"].([]any)) != 0 {
		t.Fatalf("after refresh: %v", me)
	}
	// the provider refuses the refresh: the session ends
	p.mu.Lock()
	p.refuse = true
	p.mu.Unlock()
	stale()
	if code, _ := jane.do(t, "GET", "/v1/me", nil, false); code != http.StatusUnauthorized {
		t.Fatalf("refused refresh: %d", code)
	}
	var n int
	_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM sessions WHERE person = 'jane.doe'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d sessions left", n)
	}

	// the provider is down: sessions live on with their last groups, nobody is logged out
	p.mu.Lock()
	p.refuse = false
	p.groups["jane.doe"] = []string{"charter-platform"}
	p.mu.Unlock()
	jane = login(t, e, p, "jane.doe", "/")
	p.srv.Close()
	stale()
	if code, me := jane.do(t, "GET", "/v1/me", nil, false); code != http.StatusOK || me["platform"] != true {
		t.Fatalf("provider down: %d %v", code, me)
	}
}

func TestTriggerGroups(t *testing.T) {
	p := newIDP(t)
	p.groups["jane.doe"] = []string{"agent-builders"}
	base, _ := setupObjectsWith(t, []string{"agent-builders"}, `{"reply":"ok"}`, `{"reply":"ok"}`)
	e := withOIDC(t, base, p)
	jane, john := login(t, e, p, "jane.doe", "/"), login(t, e, p, "john.roe", "/")

	say := func(b *browser) int { // jane: create, open a conversation, talk
		t.Helper()
		code, obj := b.do(t, "POST", "/v1/agents/builder/objects", map[string]any{"connection": "platform"}, true)
		if code != http.StatusCreated {
			t.Fatalf("create: %d %v", code, obj)
		}
		id := obj["id"].(string)
		code, conv := b.do(t, "POST", "/v1/objects/"+id+"/conversations", map[string]any{}, true)
		if code != http.StatusCreated {
			t.Fatalf("conversation: %d %v", code, conv)
		}
		cid := conv["conversation"].(map[string]any)["id"].(string)
		code, _ = b.do(t, "POST", "/v1/objects/"+id+"/conversations/"+cid+"/messages", map[string]any{"message_id": "m1", "text": "hi"}, true)
		return code
	}
	if code := say(jane); code != http.StatusAccepted {
		t.Fatalf("member of the group: %d", code)
	}
	// outside the group a person cannot even start a draft: the agent is not there for him
	if code, out := john.do(t, "POST", "/v1/agents/builder/objects", map[string]any{"connection": "platform"}, true); code != http.StatusNotFound {
		t.Fatalf("create outside the group: %d %v", code, out)
	}
	// a draft john got a role on still refuses his messages
	code, obj := jane.do(t, "POST", "/v1/agents/builder/objects", map[string]any{"connection": "platform"}, true)
	if code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	id := obj["id"].(string)
	if code, out := jane.do(t, "PUT", "/v1/objects/"+id+"/members", []map[string]any{{"person": "jane.doe", "role": "owner"}, {"person": "john.roe", "role": "member"}}, true); code != http.StatusOK {
		t.Fatalf("members: %d %v", code, out)
	}
	if code, _ := john.do(t, "POST", "/v1/objects/"+id+"/conversations", map[string]any{}, true); code != http.StatusForbidden {
		t.Fatalf("conversation outside the group: %d", code)
	}
	_, conv := jane.do(t, "POST", "/v1/objects/"+id+"/conversations", map[string]any{}, true)
	cid := conv["conversation"].(map[string]any)["id"].(string)
	if code, _ := john.do(t, "POST", "/v1/objects/"+id+"/conversations/"+cid+"/messages", map[string]any{"message_id": "m1", "text": "hi"}, true); code != http.StatusForbidden {
		t.Fatalf("outside the group: %d", code)
	}
}

func TestResolveAsPerson(t *testing.T) {
	scn := run.Scenario{Name: "triage", Level: 1, ModelClass: "c", Autonomy: "act", Action: "jira.create_issue",
		Approval: &run.Approval{Timeout: run.Duration(time.Hour), OnTimeout: "cancel"}}
	p := newIDP(t)
	e := withOIDC(t, setup(t, scn, `{"summary":"x"}`), p)
	_, out := launch(t, e, "kestra-token")
	runID := out["runs"].([]any)[0].(map[string]any)["run_id"].(string)
	var wait, fp string
	for i := 0; i < 200 && wait == ""; i++ {
		if r, ok := e.ch.LastApproval(); ok {
			wait, fp = r.WaitID, r.Fingerprint
		}
		time.Sleep(50 * time.Millisecond)
	}
	path, body := "/v1/waits/"+wait+"/resolve", map[string]any{"decision": "approve", "fingerprint": fp}
	jane, john := login(t, e, p, "jane.doe", "/"), login(t, e, p, "john.roe", "/")

	// a wait without an object of an agent jane does not own is not there for her
	if code, out := jane.do(t, "POST", path, body, true); code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("no object: %d %v", code, out)
	}
	// the run is about an object jane owns: jane answers, john does not
	ctx := tenant.Background()
	oid := uuid.New()
	if _, err := e.pool.Exec(ctx, `INSERT INTO objects (id, agent, connection, key, agent_version_id, created_by)
		SELECT $1, agent, connection, 'k', agent_version_id, 'jane.doe' FROM runs WHERE id = $2`, oid, runID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id)
		SELECT $1, username, CASE username WHEN 'jane.doe' THEN 'owner' ELSE 'member' END, 'test', id
		FROM accounts WHERE username IN ('jane.doe', 'john.roe')`, oid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE runs SET object_id = $1 WHERE id = $2`, oid, runID); err != nil {
		t.Fatal(err)
	}
	if code, _ := john.do(t, "POST", path, body, true); code != http.StatusForbidden {
		t.Fatalf("member: %d", code)
	}
	if code, out := jane.do(t, "POST", path, body, true); code != http.StatusOK || out["by"] != "jane.doe" {
		t.Fatalf("owner: %d %v", code, out)
	}
	if status := waitStatus(t, e, runID); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}

	// a wait without an object: the owner of the agent and the platform answer it, a service token does not
	next := func(group string) (string, string) {
		t.Helper()
		before, _ := e.ch.LastApproval()
		hook := strings.Replace(webhook, `"g1"`, `"`+group+`"`, 1)
		hook = strings.ReplaceAll(hook, `"fp1"`, `"fp-`+group+`"`)
		// the platform hands the run in: after the transfer the agent is john's, not a service token's
		if code, out := call(t, e, "POST", "/v1/launches/alertmanager?agent=alert-triage&scenario=triage&connection=sre", "cli-token",
			json.RawMessage(hook)); code != http.StatusAccepted {
			t.Fatalf("launch: %d %v", code, out)
		}
		for i := 0; i < 200; i++ {
			if r, ok := e.ch.LastApproval(); ok && r.WaitID != before.WaitID {
				return "/v1/waits/" + r.WaitID + "/resolve", r.Fingerprint
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no new wait")
		return "", ""
	}
	path, fp = next("g2")
	body = map[string]any{"decision": "approve", "fingerprint": fp}
	if code, _ := call(t, e, "POST", path, "kestra-token", body); code != http.StatusForbidden {
		t.Fatalf("a service token: %d", code)
	}
	if code, out := john.do(t, "POST", path, body, true); code != http.StatusNotFound {
		t.Fatalf("john before he owns the agent: %d %v", code, out)
	}
	var johnID string
	_ = e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'john.roe'`).Scan(&johnID)
	if code, out := call(t, e, "POST", "/v1/agents/alert-triage/transfer", "cli-token", map[string]string{"account": johnID}); code != http.StatusOK {
		t.Fatalf("transfer: %d %v", code, out)
	}
	if code, out := john.do(t, "POST", path, body, true); code != http.StatusOK || out["by"] != "john.roe" {
		t.Fatalf("the owner of the agent: %d %v", code, out)
	}
	p.groups["pat.lee"] = []string{"charter-platform"}
	pat := login(t, e, p, "pat.lee", "/")
	path, fp = next("g3")
	if code, out := pat.do(t, "POST", path, map[string]any{"decision": "approve", "fingerprint": fp}, true); code != http.StatusOK || out["by"] != "pat.lee" {
		t.Fatalf("a person of the platform: %d %v", code, out)
	}
}

func TestTokenLogin(t *testing.T) {
	base, _ := setupObjects(t)
	// no provider yet: the platform logs in to the UI with its token
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	s := &api.Server{Pool: base.s.Pool, Engine: base.s.Engine, Tokens: base.s.Tokens, Platform: base.s.Platform, Log: slog.Default(),
		OIDC: &api.OIDC{RedirectURL: srv.URL + "/v1/auth/callback"}}
	if err := s.OIDC.Validate(); err != nil {
		t.Fatal(err)
	}
	h = s.Handler()
	t.Cleanup(s.StopStreams)
	e := base
	e.srv, e.s = srv, s

	if code, out := call(t, e, "GET", "/v1/auth/config", "", nil); code != http.StatusOK || out["oidc"] != false || out["token"] != true ||
		len(out["missing"].([]any)) != 0 {
		t.Fatalf("config: %d %v", code, out)
	}
	if resp, _ := http.Get(srv.URL + "/v1/auth/login"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("oidc login without a provider: %d", resp.StatusCode)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{c: &http.Client{Jar: jar}, e: e}
	tokenLogin := func(tok string, ui bool) int {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/auth/token", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		if ui {
			req.Header.Set("Origin", srv.URL)
			req.Header.Set("X-Charter-Request", "1")
		}
		resp, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := tokenLogin("platform-token", false); code != http.StatusForbidden {
		t.Fatalf("cross-site token login: %d", code)
	}
	if code := tokenLogin("wrong-token-0123456789", true); code != http.StatusUnauthorized {
		t.Fatalf("unknown token: %d", code)
	}
	if code := tokenLogin("alice-token", true); code != http.StatusForbidden {
		t.Fatalf("not a platform token: %d", code)
	}
	if code := tokenLogin("platform-token", true); code != http.StatusOK {
		t.Fatalf("platform token: %d", code)
	}
	if _, err := e.pool.Exec(tenant.Background(), `UPDATE sessions SET refreshed_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	code, me := b.do(t, "GET", "/v1/me", nil, false)
	if acct, _ := me["account"].(map[string]any); code != http.StatusOK || me["person"] != "ops" || me["kind"] != "person" || me["platform"] != true ||
		acct["username"] != "platform" {
		t.Fatalf("me: %d %v", code, me)
	}
	// the session acts as the service account, as the token does
	var svc, tokenName string
	_ = e.pool.QueryRow(tenant.Background(), `SELECT s.token_name, a.username FROM sessions s JOIN accounts a ON a.id = s.account_id WHERE s.token_name <> ''`).
		Scan(&tokenName, &svc)
	if svc != "platform" || tokenName != "ops" {
		t.Fatalf("token session: account %q, token %q", svc, tokenName)
	}
	if code, st := b.do(t, "GET", "/v1/status", nil, false); code != http.StatusOK || st["drivers"] == nil {
		t.Fatalf("status for a platform person: %d %v", code, st)
	}
	if code, out := b.do(t, "POST", "/v1/auth/logout", nil, true); code != http.StatusOK || out["logout_url"] != nil {
		t.Fatalf("logout: %d %v", code, out)
	}
	if code, _ := b.do(t, "GET", "/v1/me", nil, false); code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", code)
	}
}

// Without CHARTER_PUBLIC_URL there is no UI login: the login page learns what is missing.
func TestAuthConfigWithoutPublicURL(t *testing.T) {
	e := setup(t, advise)
	code, out := call(t, e, "GET", "/v1/auth/config", "", nil)
	if code != http.StatusOK || out["oidc"] != false || out["token"] != false {
		t.Fatalf("config: %d %v", code, out)
	}
	if m, _ := out["missing"].([]any); len(m) != 1 || m[0] != "CHARTER_PUBLIC_URL" {
		t.Fatalf("missing %v", out["missing"])
	}
	if code, _ := call(t, e, "POST", "/v1/auth/token", "kestra-token", nil); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("token login without a public URL: %d", code)
	}
}

// The status of the installation is for the platform and systems; a person without the role is refused.
func TestStatus(t *testing.T) {
	base, _ := setupObjects(t)
	base.s.Version = "v9.9.9"
	set := driver.Set{Model: driver.NotConfiguredModel{Missing: []string{"CHARTER_MODEL_KEY"}}, Tools: tools.New(tools.Config{})}
	base.s.Status = func() driver.Status { return driver.StatusOf(set) }
	p := newIDP(t)
	e := withOIDC(t, base, p)
	e.s.Version, e.s.Status = base.s.Version, base.s.Status

	code, st := call(t, e, "GET", "/v1/status", "platform-token", nil)
	if code != http.StatusOK || st["version"] != "v9.9.9" || st["retention_days"] != float64(0) {
		t.Fatalf("status: %d %v", code, st)
	}
	drv := st["drivers"].(map[string]any)
	model := drv["model"].(map[string]any)
	if model["configured"] != false || model["missing"].([]any)[0] != "CHARTER_MODEL_KEY" {
		t.Fatalf("model %v", model)
	}
	if tl := drv["tools"].(map[string]any); tl["configured"] != false || tl["missing"].([]any)[0] != "an integrations file (agentctl integrations apply)" {
		t.Fatalf("tools without a registry %v", tl)
	}
	if ch := drv["channels"].(map[string]any); ch["configured"] != false || len(ch["missing"].([]any)) != 2 {
		t.Fatalf("channels %v", ch)
	}
	if j := drv["journal"].(map[string]any); j["store"] != "postgres" {
		t.Fatalf("journal %v", j)
	}
	// spec 022: the role of the tests (testdb.AppRole) is held by the policies and owns nothing
	if tn, _ := st["tenancy"].(map[string]any); tn["organizations"] != float64(1) || tn["rls"] != "on" || tn["reason"] != "" {
		t.Fatalf("tenancy %v", st["tenancy"])
	}
	if code, _ := call(t, e, "GET", "/v1/status", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("without login: %d", code)
	}
	p.groups["pat.lee"] = []string{"charter-platform"}
	if code, _ := login(t, e, p, "pat.lee", "/").do(t, "GET", "/v1/status", nil, false); code != http.StatusOK {
		t.Fatalf("a person of the platform group: %d", code)
	}
	if code, _ := login(t, e, p, "jane.doe", "/").do(t, "GET", "/v1/status", nil, false); code != http.StatusForbidden {
		t.Fatalf("a person without the platform role: %d", code)
	}
}
