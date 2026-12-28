// Package oauthtest is a service with a sign-in page for tests: a system behind a key and the server that gives keys to it,
// which can be made to misbehave the ways real ones and hostile ones do.
package oauthtest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Server is the service. The fields are read on every request, under Set.
type Server struct {
	URL string

	mu sync.Mutex
	Knobs
	clients map[string]registered
	codes   map[string]grant
	rights  map[string]*grant
	access  map[string]issued
	// spent are rights that worked once already.
	spent map[string]*grant
	calls map[string]int
	// Logo is the picture the last client came with, Revoked the forms of what was taken back.
	Logo    string
	Revoked []url.Values
	// Protected is the system behind the key.
	protected http.Handler
}

// Knobs are how the service behaves.
type Knobs struct {
	// Lives is how long a token works, an hour when zero.
	Lives time.Duration
	// OneTime: a right to renew works once; the second use ends the whole sign-in.
	OneTime bool
	// NoRenewal: no right to renew is given.
	NoRenewal bool
	// Open: the system answers without a key, as far as the refusal goes.
	Open bool
	// NoRegistration: clients are not registered.
	NoRegistration bool
	// Methods are the ways a client names itself, none and both secrets when nil.
	Methods []string
	// NamesItself adds iss to what the browser brings back and promises it; Forgets promises only.
	NamesItself, Forgets bool
	// Issuer and Resource replace what the documents say.
	Issuer, Resource string
	// TokenURL, AuthURL and Servers replace addresses in the documents.
	TokenURL, AuthURL string
	Servers           []string
	// Fail answers the token address with this status and error.
	Fail     int
	FailWith string
	// Cut breaks the connection on the next token request: Before – nothing was done yet, After – the right is spent.
	CutBefore, CutAfter bool
	// Redirect sends the token request elsewhere.
	Redirect string
	// Who is the account that signs in.
	Who string
	// Refuse: the person said no on the page.
	Refuse bool
	// Lag: a new token or right is not known for this long after it was given.
	Lag time.Duration
	// Under: a browser may come back to any address under one of the application. Lax: nobody looks at the verifier.
	Under, Lax bool
	// Revokes: the server takes back what it gave, at /revoke. RevokeFail is the status it refuses with.
	Revokes    bool
	RevokeFail int
	// NoLogo: a client that shows a picture is not registered.
	NoLogo bool
	// Slow holds the answer to a renewal, after the right was spent.
	Slow time.Duration
	// Offline: the server has offline_access.
	Offline bool
}

type registered struct {
	secret, method string
	back           []string
}

type grant struct {
	client, back, challenge, resource, who string
	scope                                  string
	dead                                   bool
	// from is when the right of now is known.
	from time.Time
}

type issued struct {
	from  time.Time
	who   string
	until time.Time
	g     *grant
}

// New starts the service; protected is the system behind the key, nil – it says who asks.
func New(t testing.TB, protected http.Handler) *Server {
	s := &Server{clients: map[string]registered{}, codes: map[string]grant{}, rights: map[string]*grant{}, spent: map[string]*grant{},
		access: map[string]issued{}, calls: map[string]int{}, protected: protected}
	s.Who = "pat"
	hs := httptest.NewServer(s)
	t.Cleanup(hs.Close)
	s.URL = hs.URL
	return s
}

// System is the address of the system.
func (s *Server) System() string { return s.URL + "/mcp" }

// Set changes how the service behaves.
func (s *Server) Set(f func(*Knobs)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.Knobs)
}

// Calls is how many times an address was asked.
func (s *Server) Calls(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[path]
}

// EndTokens ends every token now; rights to renew go on. EndAll ends those too, as a person who takes the access back does.
func (s *Server) EndTokens() { s.end(false) }
func (s *Server) EndAll()    { s.end(true) }

// Forget drops the registrations.
func (s *Server) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.clients)
}

func (s *Server) end(rights bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.access)
	if rights {
		for _, g := range s.rights {
			g.dead = true
		}
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls[r.URL.Path]++
	k := s.Knobs
	s.mu.Unlock()
	switch {
	case r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
		answer(w, 200, map[string]any{"resource": or(k.Resource, s.System()), "authorization_servers": orList(k.Servers, s.URL),
			"scopes_supported": []string{"read", "write"}})
	case r.URL.Path == "/.well-known/oauth-authorization-server":
		m := map[string]any{"issuer": or(k.Issuer, s.URL), "authorization_endpoint": or(k.AuthURL, s.URL+"/authorize"),
			"token_endpoint": or(k.TokenURL, s.URL+"/token"), "response_types_supported": []string{"code"},
			"code_challenge_methods_supported": []string{"S256"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported":          orList(k.Methods, "none", "client_secret_basic", "client_secret_post"),
			"authorization_response_iss_parameter_supported": k.NamesItself || k.Forgets}
		if !k.NoRegistration {
			m["registration_endpoint"] = s.URL + "/register"
		}
		if k.Revokes {
			m["revocation_endpoint"] = s.URL + "/revoke"
		}
		if k.Offline {
			m["scopes_supported"] = []string{"read", "write", "offline_access"}
		}
		answer(w, 200, m)
	case r.URL.Path == "/register" && r.Method == http.MethodPost && !k.NoRegistration:
		s.register(w, r)
	case r.URL.Path == "/authorize":
		s.authorize(w, r, k)
	case r.URL.Path == "/revoke" && r.Method == http.MethodPost:
		s.revoke(w, r, k)
	case r.URL.Path == "/token" && r.Method == http.MethodPost:
		s.token(w, r, k)
	case r.URL.Path == "/mcp":
		s.system(w, r, k)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Back   []string `json:"redirect_uris"`
		Method string   `json:"token_endpoint_auth_method"`
		Logo   string   `json:"logo_uri"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Back) == 0 {
		answer(w, 400, map[string]any{"error": "invalid_client_metadata"})
		return
	}
	s.mu.Lock()
	picky := s.NoLogo
	s.Logo = in.Logo
	s.mu.Unlock()
	if picky && in.Logo != "" {
		answer(w, 400, map[string]any{"error": "invalid_client_metadata"})
		return
	}
	id, c := "client-"+word(), registered{method: in.Method, back: in.Back}
	out := map[string]any{"client_id": id, "redirect_uris": in.Back, "token_endpoint_auth_method": in.Method}
	if in.Method != "none" {
		c.secret = "secret/" + word() + "+="
		out["client_secret"], out["client_secret_expires_at"] = c.secret, 0
	}
	s.mu.Lock()
	s.clients[id] = c
	s.mu.Unlock()
	answer(w, 201, out)
}

// authorize is the page where a person says yes; here nobody has to press anything.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, k Knobs) {
	q := r.URL.Query()
	s.mu.Lock()
	c, ok := s.clients[q.Get("client_id")]
	s.mu.Unlock()
	known := slices.ContainsFunc(c.back, func(b string) bool {
		return b == q.Get("redirect_uri") || k.Under && strings.HasPrefix(q.Get("redirect_uri"), b+"/")
	})
	if !ok || !known || q.Get("code_challenge_method") != "S256" || q.Get("resource") == "" {
		http.Error(w, "this application is not known here", http.StatusBadRequest)
		return
	}
	back := url.Values{"state": {q.Get("state")}}
	if k.Refuse {
		back.Set("error", "access_denied")
	} else {
		code := "code-" + word()
		s.mu.Lock()
		s.codes[code] = grant{client: q.Get("client_id"), back: q.Get("redirect_uri"), challenge: q.Get("code_challenge"),
			resource: q.Get("resource"), who: k.Who, scope: q.Get("scope")}
		s.mu.Unlock()
		back.Set("code", code)
	}
	if k.NamesItself {
		back.Set("iss", or(k.Issuer, s.URL))
	}
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request, k Knobs) {
	if k.Redirect != "" {
		http.Redirect(w, r, k.Redirect, http.StatusTemporaryRedirect)
		return
	}
	if k.Fail != 0 {
		answer(w, k.Fail, map[string]any{"error": k.FailWith, "error_description": "about " + r.FormValue("refresh_token")})
		return
	}
	if k.CutBefore {
		s.Set(func(k *Knobs) { k.CutBefore = false })
		cut(w)
		return
	}
	_ = r.ParseForm()
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if k.Slow > 0 && r.PostForm.Get("grant_type") == "refresh_token" {
		defer time.Sleep(k.Slow) // the lock is let go first
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[id]
	if !ok || c.secret != secret || c.method == "client_secret_basic" != basic {
		answer(w, 401, map[string]any{"error": "invalid_client"})
		return
	}
	bad := func() { answer(w, 400, map[string]any{"error": "invalid_grant"}) }
	var g *grant
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		got, ok := s.codes[r.PostForm.Get("code")]
		delete(s.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || got.client != id || got.back != r.PostForm.Get("redirect_uri") || got.resource != r.PostForm.Get("resource") ||
			!k.Lax && got.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			bad()
			return
		}
		g = &got
	case "refresh_token":
		right := r.PostForm.Get("refresh_token")
		if old := s.spent[right]; old != nil {
			old.dead = true // somebody has a copy
		}
		g = s.rights[right]
		if g == nil || g.dead || g.client != id || g.resource != r.PostForm.Get("resource") || time.Now().Before(g.from) {
			bad()
			return
		}
		if k.OneTime {
			delete(s.rights, right)
			s.spent[right] = g
		}
	default:
		answer(w, 400, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	lives := k.Lives
	if lives == 0 {
		lives = time.Hour
	}
	tok := "token-" + word()
	s.access[tok] = issued{from: time.Now().Add(k.Lag), who: g.who, until: time.Now().Add(lives), g: g}
	out := map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(lives.Seconds()), "scope": g.scope}
	if !k.NoRenewal && (k.OneTime || r.PostForm.Get("grant_type") == "authorization_code") {
		right := "right-" + word()
		s.rights[right] = g
		g.from = time.Now().Add(k.Lag)
		out["refresh_token"] = right
	}
	if k.CutAfter {
		s.CutAfter = false
		cut(w)
		return
	}
	answer(w, 200, out)
}

// Who asks the system with a token, "" – nobody.
func (s *Server) Holder(r *http.Request) string {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.access[tok]; ok && !time.Now().Before(a.from) && time.Now().Before(a.until) && !a.g.dead {
		return a.who
	}
	return ""
}

func (s *Server) system(w http.ResponseWriter, r *http.Request, k Knobs) {
	who := s.Holder(r)
	if who == "" && !k.Open {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.URL+`/.well-known/oauth-protected-resource/mcp", scope="read"`)
		http.Error(w, "sign in", http.StatusUnauthorized)
		return
	}
	if s.protected != nil {
		s.protected.ServeHTTP(w, r)
		return
	}
	answer(w, 200, map[string]any{"who": who})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func cut(w http.ResponseWriter) {
	if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
		_ = c.Close()
	}
}

func word() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func orList(a []string, b ...string) []string {
	if a != nil {
		return a
	}
	return b
}

// MakeApp is an application somebody made at the service by hand.
func (s *Server) MakeApp(back ...string) (id, secret string) {
	id, secret = "app-"+word(), "secret/"+word()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[id] = registered{secret: secret, method: "client_secret_basic", back: back}
	return id, secret
}

// NewSecret changes the secret of an application, and Knows adds an address to come back to.
func (s *Server) NewSecret(id string) string {
	secret := "secret/" + word()
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.clients[id]
	c.secret = secret
	s.clients[id] = c
	return secret
}

func (s *Server) Knows(id, back string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.clients[id]
	c.back = append(slices.Clone(c.back), back)
	s.clients[id] = c
}

// revoke takes back a grant by either of its tokens; one it does not know is a success too.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request, k Knobs) {
	_ = r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Revoked = append(s.Revoked, r.PostForm)
	if k.RevokeFail != 0 {
		answer(w, k.RevokeFail, map[string]any{"error": "invalid_request"})
		return
	}
	t := r.PostForm.Get("token")
	if g := s.rights[t]; g != nil {
		g.dead = true
	}
	if a, ok := s.access[t]; ok {
		a.g.dead = true
	}
}

// Taken is what was taken back so far, and Living how many grants still work.
func (s *Server) Taken() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Revoked)
}

func (s *Server) Living() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	alive := map[*grant]bool{}
	for _, a := range s.access {
		if !a.g.dead {
			alive[a.g] = true
		}
	}
	return len(alive)
}
