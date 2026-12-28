package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/oauth"
	"github.com/charterhq/charter/internal/oauth/oauthtest"
)

const back = "http://localhost:47813/v1/oauth/callback/ab"

func anywhere(string) (*http.Client, error) { return &http.Client{Timeout: 5 * time.Second}, nil }

func signIn(t *testing.T, s *oauthtest.Server, h oauth.HTTP) (*oauth.Server, *oauth.Registration, *oauth.Token) {
	t.Helper()
	srv, err := oauth.Discover(t.Context(), h, s.System(), "")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := oauth.Register(t.Context(), h, srv, back, srv.Scopes)
	if err != nil {
		t.Fatal(err)
	}
	q := browse(t, srv, reg)
	if !oauth.NamedRight(srv, q.Get("iss")) || q.Get("state") != "st" {
		t.Fatalf("came back with %v", q)
	}
	tok, err := oauth.Exchange(t.Context(), h, srv, reg, back, q.Get("code"), "verifier")
	if err != nil {
		t.Fatal(err)
	}
	return srv, reg, tok
}

// browse opens the page and gives what the browser brings back.
func browse(t *testing.T, srv *oauth.Server, reg *oauth.Registration) url.Values {
	t.Helper()
	sum := sha256.Sum256([]byte("verifier"))
	at, err := oauth.Page(srv, reg, oauth.Ask{Back: back, State: "st", Challenge: base64.RawURLEncoding.EncodeToString(sum[:]),
		Scopes: srv.Scopes, Extra: map[string]string{"prompt": "consent", "state": "theirs"}})
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(at)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	u, err := resp.Location()
	if err != nil {
		t.Fatalf("the page answered %s: %v", resp.Status, err)
	}
	return u.Query()
}

func who(t *testing.T, s *oauthtest.Server, tok string) string {
	t.Helper()
	r, _ := http.NewRequest(http.MethodGet, s.System(), nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return s.Holder(r)
}

func TestSignInAndRenew(t *testing.T) {
	for name, tc := range map[string]struct {
		knobs  oauthtest.Knobs
		method string
		scopes []string
	}{
		"public client":         {oauthtest.Knobs{Who: "pat"}, "none", []string{"read"}},
		"secret in the header":  {oauthtest.Knobs{Who: "pat", Methods: []string{"client_secret_basic"}}, "client_secret_basic", []string{"read"}},
		"secret in the form":    {oauthtest.Knobs{Who: "pat", Methods: []string{"private_key_jwt", "client_secret_post"}}, "client_secret_post", []string{"read"}},
		"names itself":          {oauthtest.Knobs{Who: "pat", NamesItself: true}, "none", []string{"read"}},
		"answers without a key": {oauthtest.Knobs{Who: "pat", Open: true}, "none", []string{"read", "write"}},
		"offline access":        {oauthtest.Knobs{Who: "pat", Offline: true}, "none", []string{"read", "offline_access"}},
		"right works once":      {oauthtest.Knobs{Who: "pat", OneTime: true}, "none", []string{"read"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := oauthtest.New(t, nil)
			s.Set(func(k *oauthtest.Knobs) { *k = tc.knobs })
			srv, reg, tok := signIn(t, s, anywhere)
			if reg.Method != tc.method || !slices.Equal(srv.Scopes, tc.scopes) || !slices.Equal(tok.Scopes, tc.scopes) {
				t.Fatalf("method %q, scopes %v, given %v", reg.Method, srv.Scopes, tok.Scopes)
			}
			if left := time.Until(tok.Until); left < 59*time.Minute || left > time.Hour {
				t.Fatalf("ends in %v", left)
			}
			if got := who(t, s, tok.Access); got != "pat" {
				t.Fatalf("the system sees %q", got)
			}
			s.EndTokens()
			again, err := oauth.Renew(t.Context(), anywhere, srv, reg, tok.Renew)
			if err != nil {
				t.Fatal(err)
			}
			if who(t, s, again.Access) != "pat" || (again.Renew != "") != tc.knobs.OneTime {
				t.Fatalf("renewed: %q, a new right: %t", who(t, s, again.Access), again.Renew != "")
			}
		})
	}
}

func TestDiscoverRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		knobs  func(s *oauthtest.Server, k *oauthtest.Knobs)
		issuer string
		want   oauth.Kind
	}{
		"another issuer than known":     {func(*oauthtest.Server, *oauthtest.Knobs) {}, "https://login.example.com", oauth.Changed},
		"document names another issuer": {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Issuer = "https://login.example.com" }, "", oauth.Invalid},
		"resource of another host":      {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Resource = "https://mail.example.com/mcp" }, "", oauth.Invalid},
		"resource beside the system":    {func(s *oauthtest.Server, k *oauthtest.Knobs) { k.Resource = s.URL + "/mc" }, "", oauth.Invalid},
		"no server named":               {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Servers = []string{} }, "", oauth.Unsupported},
		"page not encrypted":            {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.AuthURL = "http://login.example.com/a" }, "", oauth.Invalid},
		"page is a script":              {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.AuthURL = "javascript:alert(1)" }, "", oauth.Invalid},
		"page with a user name":         {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.AuthURL = "https://linear.app@evil.example.com/" }, "", oauth.Invalid},
		"nobody at the server":          {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Servers = []string{"http://127.0.0.1:1"} }, "", oauth.Temporary},
	} {
		t.Run(name, func(t *testing.T) {
			s := oauthtest.New(t, nil)
			s.Set(func(k *oauthtest.Knobs) { tc.knobs(s, k) })
			if _, err := oauth.Discover(t.Context(), anywhere, s.System(), tc.issuer); oauth.KindOf(err) != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
	s := oauthtest.New(t, nil)
	if _, err := oauth.Discover(t.Context(), anywhere, s.System(), s.URL); err != nil {
		t.Fatalf("the known issuer: %v", err)
	}
	s.Set(func(k *oauthtest.Knobs) { k.Servers, k.Issuer = []string{s.URL + "/"}, s.URL+"/" })
	if srv, err := oauth.Discover(t.Context(), anywhere, s.System(), ""); err != nil || srv.Issuer != s.URL+"/" {
		t.Fatalf("an issuer with a slash at the end: %v", err)
	}
	s.Set(func(k *oauthtest.Knobs) { k.Servers, k.Issuer, k.Resource = nil, "", s.URL })
	if srv, err := oauth.Discover(t.Context(), anywhere, s.System(), ""); err != nil || srv.Resource != s.URL {
		t.Fatalf("the resource is the whole host: %v", err)
	}
	s.Set(func(k *oauthtest.Knobs) { k.NoRegistration = true })
	srv, err := oauth.Discover(t.Context(), anywhere, s.System(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = oauth.Register(t.Context(), anywhere, srv, back, nil); oauth.KindOf(err) != oauth.AppNeeded {
		t.Fatalf("no registration: %v", err)
	}
}

// Every address a server names is asked about on its own, and none is reached when it is closed.
func TestEveryAddressIsChecked(t *testing.T) {
	s, other := oauthtest.New(t, nil), oauthtest.New(t, nil)
	closed := func(address string) (*http.Client, error) {
		if strings.HasPrefix(address, other.URL) {
			return nil, errors.New("a private network")
		}
		return anywhere(address)
	}
	s.Set(func(k *oauthtest.Knobs) { k.Servers = []string{other.URL} })
	if _, err := oauth.Discover(t.Context(), closed, s.System(), ""); oauth.KindOf(err) != oauth.Closed {
		t.Fatalf("the server of sign-in: %v", err)
	}
	s.Set(func(k *oauthtest.Knobs) { k.Servers = nil })
	srv, reg, tok := signIn(t, s, closed)
	srv.TokenURL = other.URL + "/token"
	if _, err := oauth.Renew(t.Context(), closed, srv, reg, tok.Renew); oauth.KindOf(err) != oauth.Closed {
		t.Fatalf("the token address: %v", err)
	}
	srv.RegisterURL = other.URL + "/register"
	if _, err := oauth.Register(t.Context(), closed, srv, back, nil); oauth.KindOf(err) != oauth.Closed {
		t.Fatalf("the registration: %v", err)
	}
	for _, p := range []string{"/token", "/register", "/.well-known/oauth-authorization-server"} {
		if n := other.Calls(p); n != 0 {
			t.Fatalf("%s was asked %d times", p, n)
		}
	}
}

func TestRenewalEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		spoil func(s *oauthtest.Server, k *oauthtest.Knobs)
		want  oauth.Kind
	}{
		"busy":              {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Fail = 503 }, oauth.Temporary},
		"too many requests": {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Fail = 429 }, oauth.Temporary},
		"cut before":        {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.CutBefore = true }, oauth.Temporary},
		"cut after":         {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.CutAfter = true }, oauth.Temporary},
		"another refusal":   {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Fail, k.FailWith = 400, "invalid_target" }, oauth.Refused},
		"error with 200":    {func(_ *oauthtest.Server, k *oauthtest.Knobs) { k.Fail, k.FailWith = 200, "invalid_grant" }, oauth.Gone},
		"sent elsewhere":    {func(s *oauthtest.Server, k *oauthtest.Knobs) { k.Redirect = s.URL + "/elsewhere" }, oauth.Invalid},
	} {
		t.Run(name, func(t *testing.T) {
			s := oauthtest.New(t, nil)
			srv, reg, tok := signIn(t, s, anywhere)
			before := s.Calls("/token")
			s.Set(func(k *oauthtest.Knobs) { tc.spoil(s, k) })
			_, err := oauth.Renew(t.Context(), anywhere, srv, reg, tok.Renew)
			if oauth.KindOf(err) != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
			if strings.Contains(err.Error(), tok.Renew) || strings.Contains(err.Error(), "about") {
				t.Fatalf("the error repeats the server: %v", err)
			}
			if n := s.Calls("/token") - before; n != 1 || s.Calls("/elsewhere") != 0 {
				t.Fatalf("%d requests, %d elsewhere", n, s.Calls("/elsewhere"))
			}
		})
	}
	s := oauthtest.New(t, nil)
	srv, reg, tok := signIn(t, s, anywhere)
	s.EndAll()
	if _, err := oauth.Renew(t.Context(), anywhere, srv, reg, tok.Renew); oauth.KindOf(err) != oauth.Gone {
		t.Fatalf("taken back: %v", err)
	}
	s.Forget()
	if _, err := oauth.Renew(t.Context(), anywhere, srv, reg, tok.Renew); oauth.KindOf(err) != oauth.Client {
		t.Fatalf("forgotten: %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := oauth.Renew(ctx, anywhere, srv, reg, tok.Renew); oauth.KindOf(err) != oauth.Temporary {
		t.Fatalf("stopped: %v", err)
	}
}

func TestWhoAnswered(t *testing.T) {
	for _, tc := range []struct {
		promised bool
		got      string
		want     bool
	}{
		{false, "", true}, {true, "", false}, {true, "https://a.example.com", true}, {false, "https://a.example.com", true},
		{false, "https://b.example.com", false}, {true, "https://a.example.com/", false},
	} {
		s := &oauth.Server{Issuer: "https://a.example.com", NamesItself: tc.promised}
		if oauth.NamedRight(s, tc.got) != tc.want {
			t.Errorf("promised %t, got %q", tc.promised, tc.got)
		}
	}
}

func TestCodeOfAnotherSignIn(t *testing.T) {
	s := oauthtest.New(t, nil)
	srv, reg, _ := signIn(t, s, anywhere)
	q := browse(t, srv, reg)
	if _, err := oauth.Exchange(t.Context(), anywhere, srv, reg, back, q.Get("code"), "of another browser"); oauth.KindOf(err) != oauth.Gone {
		t.Fatalf("got %v", err)
	}
	s.Set(func(k *oauthtest.Knobs) { k.Refuse = true })
	if q = browse(t, srv, reg); q.Get("code") != "" || oauth.Code(q.Get("error")) != "access_denied" || oauth.Code("<b>") != "" {
		t.Fatalf("the person refused: %v", q)
	}
}

// Slack and GitHub put commas between the rights.
func TestScopesWithCommas(t *testing.T) {
	for _, body := range []string{`{"access_token":"a","scope":"chat:write,users:read"}`, `{"access_token":"a","scope":"chat:write users:read"}`} {
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		tok, err := oauth.Renew(t.Context(), anywhere, &oauth.Server{TokenURL: hs.URL}, &oauth.Registration{ID: "c", Method: "none"}, "right")
		hs.Close()
		if err != nil || !slices.Equal(tok.Scopes, []string{"chat:write", "users:read"}) {
			t.Errorf("%s: %+v %v", body, tok, err)
		}
	}
}
