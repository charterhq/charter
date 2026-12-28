// Package oauth is the client side of signing in to a system on the page of its own service: it finds the server where
// people sign in, registers Charter there, and turns what the browser brings back into a token that it can renew.
//
// It keeps nothing and knows nothing of who signs in or of the protocol the system speaks. The caller gives an HTTP client
// for every address, for each of them came from somebody else's server and is checked on its own.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Kind is what went wrong, for the caller to act on.
type Kind string

const (
	// Temporary: the server did not answer or is busy, the same request may work later.
	Temporary Kind = "temporary"
	// Gone: the server takes this code or this right to renew no more, a person has to sign in again.
	Gone Kind = "gone"
	// Client: the server does not know the registration, whoever made it.
	Client Kind = "client"
	// Unsupported: nobody can sign in here the way Charter does it.
	Unsupported Kind = "unsupported"
	// AppNeeded: the server registers nobody by itself, somebody has to make an application there.
	AppNeeded Kind = "app_needed"
	// Changed: the server names another place to sign in than the one that is known.
	Changed Kind = "changed"
	// Closed: the core may not go to one of the addresses.
	Closed Kind = "closed"
	// Invalid: the answer is not what the protocol says.
	Invalid Kind = "invalid"
	// Refused: the server said no for another reason.
	Refused Kind = "refused"
)

// Error says what failed and where. It never carries a word of the answer: a server may repeat a code or a token in it.
type Error struct {
	Op   string
	Host string
	Kind Kind
	// Code is the error of the protocol, only when it is one of those the protocol names.
	Code string
}

func (e *Error) Error() string {
	s := "oauth: " + e.Op + " at " + e.Host + ": " + string(e.Kind)
	if e.Code != "" {
		s += " (" + e.Code + ")"
	}
	return s
}

// KindOf is the kind of an error of this package, "" for another one.
func KindOf(err error) Kind {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind
	}
	return ""
}

// HTTP gives the client that may go to an address. An error means the core does not go there.
type HTTP func(address string) (*http.Client, error)

// maxAnswer bounds an answer of a server; the documents of real ones are a few kilobytes.
const maxAnswer = 1 << 20

// Server is where people sign in to a system.
type Server struct {
	// Resource names the system in every request, as the system itself writes it.
	Resource string
	// Issuer is the name of the server, letter by letter: the browser brings it back.
	Issuer                 string
	AuthURL, TokenURL      string
	RegisterURL, RevokeURL string
	// Scopes are the rights the system asks for when nobody says which.
	Scopes []string
	// Methods are the ways a client may name itself at TokenURL.
	Methods []string
	// NamesItself: the server promised to say who it is when it sends the browser back.
	NamesItself bool
	// Errors are words of its own the server refuses with, and what they are in the protocol.
	Errors map[string]string
}

// TokenHost is the host the secret of a client goes to.
func (s *Server) TokenHost() string { return hostOf(s.TokenURL) }

// MethodOf is how a client somebody made at the server names itself there, "" – not this way.
func (s *Server) MethodOf(secret bool) string {
	switch {
	case !secret:
		return first([]string{"none"}, s.Methods)
	case len(s.Methods) == 0:
		return "client_secret_basic" // what a server that names no methods means
	}
	return first([]string{"client_secret_basic", "client_secret_post"}, s.Methods)
}

// Host is the host a person sees before they go there.
func (s *Server) Host() string { return hostOf(s.AuthURL) }

// Discover asks a system where people sign in to it. With an issuer only that one will do.
func Discover(ctx context.Context, h HTTP, system, issuer string) (*Server, error) {
	const op = "discovery"
	sys, err := url.Parse(system)
	if err != nil || sys.Host == "" {
		return nil, &Error{Op: op, Host: "?", Kind: Invalid}
	}
	c, err := client(h, op, system)
	if err != nil {
		return nil, err
	}
	named, scopes, err := challenge(ctx, c, system)
	if err != nil {
		return nil, err
	}
	res, err := resource(ctx, h, sys, named)
	if err != nil {
		return nil, err
	}
	at := res.Servers[0]
	if issuer != "" {
		i := slices.IndexFunc(res.Servers, func(s string) bool { return same(s, issuer) })
		if i < 0 {
			return nil, &Error{Op: op, Host: sys.Host, Kind: Changed}
		}
		at = res.Servers[i]
	}
	// the known place of the document is after the name of the host: a slash at the end of that is no path
	if u, err := url.Parse(at); err == nil && u.Path == "/" {
		at = strings.TrimSuffix(at, "/")
	}
	if c, err = client(h, op, at); err != nil {
		return nil, err
	}
	meta, err := auth.GetAuthServerMetadata(ctx, at, c)
	switch {
	case err != nil && failed(err):
		return nil, &Error{Op: op, Host: hostOf(at), Kind: Temporary}
	case err != nil:
		return nil, &Error{Op: op, Host: hostOf(at), Kind: Invalid}
	case meta == nil, !slices.Contains(meta.CodeChallengeMethodsSupported, "S256"):
		return nil, &Error{Op: op, Host: hostOf(at), Kind: Unsupported}
	case issuer != "" && meta.Issuer != issuer:
		return nil, &Error{Op: op, Host: hostOf(at), Kind: Changed}
	case !page(meta.AuthorizationEndpoint), !page(meta.TokenEndpoint):
		return nil, &Error{Op: op, Host: hostOf(at), Kind: Invalid}
	}
	if len(scopes) == 0 {
		scopes = res.Scopes
	}
	// without it some servers give no right to renew
	if slices.Contains(meta.ScopesSupported, "offline_access") && !slices.Contains(scopes, "offline_access") {
		scopes = append(slices.Clone(scopes), "offline_access")
	}
	return &Server{Resource: res.Resource, Issuer: meta.Issuer, AuthURL: meta.AuthorizationEndpoint, TokenURL: meta.TokenEndpoint,
		RegisterURL: meta.RegistrationEndpoint, RevokeURL: meta.RevocationEndpoint, Scopes: scopes,
		Methods: meta.TokenEndpointAuthMethodsSupported, NamesItself: meta.AuthorizationResponseIssParameterSupported}, nil
}

// challenge asks the system without a key: a refusal may name the document that describes it and the rights to ask for.
// A system that refuses nothing still may have the document at the known place.
func challenge(ctx context.Context, c *http.Client, system string) (document string, scopes []string, err error) {
	resp, err := do(ctx, c, "discovery", http.MethodGet, system, nil, nil)
	if err != nil {
		return "", nil, err
	}
	drain(resp)
	if resp.StatusCode != http.StatusUnauthorized {
		return "", nil, nil
	}
	list, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return "", nil, nil
	}
	for _, ch := range list {
		if ch.Scheme == "bearer" {
			return ch.Params["resource_metadata"], strings.Fields(ch.Params["scope"]), nil
		}
	}
	return "", nil, nil
}

// described is the document of a system (RFC 9728), the part that is needed.
type described struct {
	Resource string   `json:"resource"`
	Servers  []string `json:"authorization_servers"`
	Scopes   []string `json:"scopes_supported"`
}

// resource reads the document of the system: where the refusal says, and at the known places.
func resource(ctx context.Context, h HTTP, sys *url.URL, named string) (*described, error) {
	const op = "discovery"
	root := sys.Scheme + "://" + sys.Host
	const known = "/.well-known/oauth-protected-resource"
	places := []string{root + known + strings.TrimSuffix(sys.EscapedPath(), "/"), root + known}
	// a document elsewhere could describe the system any way it likes
	if n, err := url.Parse(named); named != "" && err == nil && n.Scheme == sys.Scheme && strings.EqualFold(n.Host, sys.Host) {
		places = append([]string{named}, places...)
	}
	for i, at := range places {
		if slices.Contains(places[:i], at) {
			continue
		}
		c, err := client(h, op, at)
		if err != nil {
			return nil, err
		}
		resp, err := do(ctx, c, op, http.MethodGet, at, nil, http.Header{"Accept": {"application/json"}})
		if err != nil {
			return nil, err
		}
		body, rerr := read(resp)
		switch {
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || rerr != nil:
			return nil, &Error{Op: op, Host: sys.Host, Kind: Temporary}
		case resp.StatusCode != http.StatusOK:
			continue
		}
		var d described
		if json.Unmarshal(body, &d) != nil {
			continue // a page for people at this place
		}
		if !covers(d.Resource, sys) {
			return nil, &Error{Op: op, Host: sys.Host, Kind: Invalid}
		}
		if len(d.Servers) == 0 {
			break
		}
		return &d, nil
	}
	return nil, &Error{Op: op, Host: sys.Host, Kind: Unsupported}
}

// covers says whether a resource is the system or the place it is in: a token for one host is not asked for by another.
func covers(resource string, sys *url.URL) bool {
	r, err := url.Parse(resource)
	if err != nil || r.Scheme != sys.Scheme || !strings.EqualFold(r.Host, sys.Host) || r.Fragment != "" || r.User != nil {
		return false
	}
	in := func(p string) string { return strings.TrimSuffix(p, "/") + "/" }
	return strings.HasPrefix(in(sys.EscapedPath()), in(r.EscapedPath()))
}

// What the page of a service shows of Charter besides its name.
const (
	Site = "https://charterhq.io"
	Logo = Site + "/logo.png"
)

// Registration is how a server knows this installation.
type Registration struct {
	ID, Secret string
	// Method is how the client names itself at the token address: none, client_secret_basic or client_secret_post.
	Method string
	// SecretUntil is when the server forgets the secret, zero – never.
	SecretUntil time.Time
}

// Register introduces Charter to a server that lets clients do that themselves.
func Register(ctx context.Context, h HTTP, s *Server, back string, scopes []string) (*Registration, error) {
	const op = "registration"
	if s.RegisterURL == "" {
		return nil, &Error{Op: op, Host: s.Host(), Kind: AppNeeded}
	}
	c, err := client(h, op, s.RegisterURL)
	if err != nil {
		return nil, err
	}
	method := "client_secret_basic" // what a server that names no methods means
	if len(s.Methods) > 0 {
		if method = first([]string{"none", "client_secret_basic", "client_secret_post"}, s.Methods); method == "" {
			return nil, &Error{Op: op, Host: s.Host(), Kind: Unsupported}
		}
	}
	kind := "web"
	if u, err := url.Parse(back); err == nil && u.Scheme == "http" {
		kind = "native" // a web application may not come back to this computer
	}
	about := &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{back}, TokenEndpointAuthMethod: method, GrantTypes: []string{"authorization_code", "refresh_token"},
		ResponseTypes: []string{"code"}, ClientName: "Charter", ClientURI: Site, LogoURI: Logo, Scope: strings.Join(scopes, " "),
		ApplicationType: kind}
	got, err := oauthex.RegisterClient(ctx, s.RegisterURL, about, c)
	if err != nil && !failed(err) {
		// a picture is no reason to stay out
		about.LogoURI = ""
		got, err = oauthex.RegisterClient(ctx, s.RegisterURL, about, c)
	}
	if err != nil {
		e := &Error{Op: op, Host: hostOf(s.RegisterURL), Kind: Refused}
		if re, ok := errors.AsType[*oauthex.ClientRegistrationError](err); ok {
			e.Code = code(re.ErrorCode)
		} else if failed(err) {
			e.Kind = Temporary
		}
		return nil, e
	}
	r := &Registration{ID: got.ClientID, Secret: got.ClientSecret, Method: method, SecretUntil: got.ClientSecretExpiresAt}
	switch m := got.TokenEndpointAuthMethod; {
	case m == "none", m == "client_secret_basic", m == "client_secret_post":
		r.Method = m // the server has the last word
	case m != "":
		return nil, &Error{Op: op, Host: hostOf(s.RegisterURL), Kind: Unsupported}
	}
	if r.Method != "none" && r.Secret == "" {
		return nil, &Error{Op: op, Host: hostOf(s.RegisterURL), Kind: Invalid}
	}
	return r, nil
}

// Ask is one sign-in as the browser takes it to the server.
type Ask struct {
	Back, State, Challenge string
	Scopes                 []string
	// Extra are parameters a service wants besides those of the protocol; they never replace one of these.
	Extra map[string]string
}

// Page is the address where a person signs in.
func Page(s *Server, r *Registration, a Ask) (string, error) {
	u, err := url.Parse(s.AuthURL)
	if err != nil {
		return "", &Error{Op: "sign-in", Host: "?", Kind: Invalid}
	}
	q := u.Query()
	for k, v := range a.Extra {
		q.Set(k, v)
	}
	q.Set("response_type", "code")
	q.Set("client_id", r.ID)
	q.Set("redirect_uri", a.Back)
	q.Set("state", a.State)
	q.Set("code_challenge", a.Challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("resource", s.Resource)
	if len(a.Scopes) > 0 {
		q.Set("scope", strings.Join(a.Scopes, " "))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// NamedRight says whether the answer the browser brought is of the server it was sent to. The names are compared letter by
// letter; a server that promised to name itself and did not is another one.
func NamedRight(s *Server, got string) bool {
	if got == "" {
		return !s.NamesItself
	}
	return got == s.Issuer
}

// Token is what a server gave.
type Token struct {
	Access string
	// Renew is the right to renew, "" – the server gave none or, on a renewal, left the one that was used.
	Renew string
	// Until is when Access ends, zero – the server did not say.
	Until time.Time
	// Scopes are the rights given, nil – those that were asked for.
	Scopes []string
}

// Exchange turns the code the browser brought into a token.
func Exchange(ctx context.Context, h HTTP, s *Server, r *Registration, back, code, verifier string) (*Token, error) {
	return token(ctx, h, "exchange", s, r, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {back},
		"code_verifier": {verifier}, "resource": {s.Resource}})
}

// Renew gives a new token for the right to renew. The request leaves once and is never repeated here: the right may work
// one time only.
func Renew(ctx context.Context, h HTTP, s *Server, r *Registration, right string) (*Token, error) {
	return token(ctx, h, "renewal", s, r, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {right}, "resource": {s.Resource}})
}

// Revoke asks the server to forget what a person allowed (RFC 7009): right is what goes on longest of what it gave. A server
// that does not know it any more has nothing to forget and says so with a success.
func Revoke(ctx context.Context, h HTTP, s *Server, r *Registration, right, hint string) error {
	const op = "revocation"
	form := url.Values{"token": {right}}
	if hint != "" {
		form.Set("token_type_hint", hint)
	}
	c, err := client(h, op, s.RevokeURL)
	if err != nil {
		return err
	}
	head := names(r, form) // before the form is written down
	resp, err := do(ctx, c, op, http.MethodPost, s.RevokeURL, strings.NewReader(form.Encode()), head)
	if err != nil {
		return err
	}
	body, err := read(resp)
	fail := func(k Kind, code string) error { return &Error{Op: op, Host: hostOf(s.RevokeURL), Kind: k, Code: code} }
	if err != nil {
		return fail(Temporary, "")
	}
	var a struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &a) // most answer nothing
	switch st := resp.StatusCode; {
	case st >= 500, st == http.StatusTooManyRequests:
		return fail(Temporary, "")
	case st < 200 || st > 299, a.Error != "", a.OK != nil && !*a.OK:
		return fail(Refused, code(a.Error))
	}
	return nil
}

// names puts into a form, or into the header, who asks; nil – nobody has to say.
func names(r *Registration, form url.Values) http.Header {
	head := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}}
	switch {
	case r == nil:
	case r.Method == "client_secret_basic":
		q := &http.Request{Header: head}
		q.SetBasicAuth(url.QueryEscape(r.ID), url.QueryEscape(r.Secret))
	case r.Method == "client_secret_post":
		form.Set("client_id", r.ID)
		form.Set("client_secret", r.Secret)
	default:
		form.Set("client_id", r.ID)
	}
	return head
}

func token(ctx context.Context, h HTTP, op string, s *Server, r *Registration, form url.Values) (*Token, error) {
	c, err := client(h, op, s.TokenURL)
	if err != nil {
		return nil, err
	}
	head := names(r, form) // before the form is written down
	resp, err := do(ctx, c, op, http.MethodPost, s.TokenURL, strings.NewReader(form.Encode()), head)
	if err != nil {
		return nil, err
	}
	fail := func(k Kind, code string) error { return &Error{Op: op, Host: hostOf(s.TokenURL), Kind: k, Code: code} }
	body, err := read(resp)
	if err != nil {
		return nil, fail(Temporary, "")
	}
	var a struct {
		Access  string `json:"access_token"`
		Type    string `json:"token_type"`
		Renew   string `json:"refresh_token"`
		Expires any    `json:"expires_in"`
		Scope   string `json:"scope"`
		Error   string `json:"error"`
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "application/x-www-form-urlencoded" {
		v, _ := url.ParseQuery(string(body))
		a.Access, a.Type, a.Renew, a.Scope, a.Error = v.Get("access_token"), v.Get("token_type"), v.Get("refresh_token"), v.Get("scope"), v.Get("error")
		a.Expires = v.Get("expires_in")
	} else {
		_ = json.Unmarshal(body, &a) // what is missing is seen below
	}
	if w, ok := s.Errors[a.Error]; ok {
		a.Error = w
	}
	switch st := resp.StatusCode; {
	case st >= 500, st == http.StatusTooManyRequests, st == http.StatusRequestTimeout,
		a.Error == "temporarily_unavailable", a.Error == "server_error":
		return nil, fail(Temporary, code(a.Error))
	case a.Error == "invalid_grant":
		return nil, fail(Gone, a.Error)
	case a.Error == "invalid_client", a.Error == "unauthorized_client", st == http.StatusUnauthorized:
		return nil, fail(Client, code(a.Error))
	case st >= 300 && st < 400: // a right to renew goes to the known address only
		return nil, fail(Invalid, "")
	case st != http.StatusOK, a.Error != "": // some servers answer 200 with an error
		return nil, fail(Refused, code(a.Error))
	case a.Access == "", a.Type != "" && !strings.EqualFold(a.Type, "bearer"), strings.ContainsAny(a.Access, "\r\n"):
		return nil, fail(Invalid, "")
	}
	t := &Token{Access: a.Access, Renew: a.Renew, Scopes: rights(a.Scope)}
	if n := seconds(a.Expires); n > 0 {
		t.Until = time.Now().Add(n)
	}
	return t, nil
}

// rights reads scope: the protocol puts spaces between them, and some services put commas.
func rights(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
}

// seconds reads expires_in: a number, or a number in quotes.
func seconds(v any) time.Duration {
	var n float64
	switch v := v.(type) {
	case float64:
		n = v
	case string:
		n, _ = strconv.ParseFloat(v, 64)
	}
	if n <= 0 || n > 100*365*24*3600 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// codes are the errors the protocol names; any other word of a server stays there.
var codes = []string{"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type",
	"invalid_scope", "invalid_target", "invalid_redirect_uri", "invalid_client_metadata", "access_denied",
	"unsupported_response_type", "server_error", "temporarily_unavailable", "login_required", "consent_required", "interaction_required"}

func code(s string) string {
	if slices.Contains(codes, s) {
		return s
	}
	return ""
}

// Code is an error the browser brought back, "" when the protocol has no such.
func Code(s string) string { return code(s) }

func client(h HTTP, op, address string) (*http.Client, error) {
	c, err := h(address)
	if err != nil {
		return nil, &Error{Op: op, Host: hostOf(address), Kind: Closed}
	}
	own := *c
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	return &own, nil
}

var errRedirect = errors.New("oauth: the server sent the request to another address")

// do sends one request. What the client says of an address stays inside: it may hold a code.
func do(ctx context.Context, c *http.Client, op, method, address string, body io.Reader, head http.Header) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, &Error{Op: op, Host: hostOf(address), Kind: Invalid}
	}
	for k, v := range head {
		r.Header[k] = v
	}
	r.GetBody = nil // the transport repeats a request it can rewind, and a right to renew works once
	resp, err := c.Do(r)
	if err != nil {
		k := Temporary
		if errors.Is(err, errRedirect) {
			k = Invalid
		}
		return nil, &Error{Op: op, Host: hostOf(address), Kind: k}
	}
	return resp, nil
}

func read(resp *http.Response) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err == nil && len(b) > maxAnswer {
		err = fmt.Errorf("oauth: the answer is too big")
	}
	return b, err
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// failed says whether nobody answered. The library gives some of its errors as text only.
func failed(err error) bool {
	if _, ok := errors.AsType[*url.Error](err); ok {
		return !errors.Is(err, errRedirect)
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return true
	}
	s := err.Error()
	return !strings.Contains(s, errRedirect.Error()) && (strings.Contains(s, "dial ") || strings.Contains(s, "bad status 5") ||
		strings.Contains(s, "with status 5") || strings.Contains(s, "with status 429") || strings.Contains(s, "EOF") || strings.Contains(s, "deadline exceeded"))
}

// page says whether an address may be opened: https, or http on this computer, with no user name in it.
func page(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

// same compares two issuers for looking one up: the document of a system may write it with a slash at the end.
func same(a, b string) bool { return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/") }

func first(wanted, have []string) string {
	for _, w := range wanted {
		if slices.Contains(have, w) {
			return w
		}
	}
	return ""
}

func hostOf(address string) string {
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		return u.Host
	}
	return "?"
}
