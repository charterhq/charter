package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/netguard"
)

// Error is a failure of a request to a server, told without the path, the query and the headers of the
// request: an operation, the origin and a class of failure. A request that never reached the server, or
// that the server refused for its key, is not sent.
type Error struct {
	Op, Origin, Class string
	notSent           bool
	signIn            bool
}

func (e *Error) Error() string { return fmt.Sprintf("%s %s: %s", e.Op, e.Origin, e.Class) }

// Unwrap makes a request that was not sent driver.ErrNotSent, and one the key has no right to driver.ErrRefused.
func (e *Error) Unwrap() error {
	switch {
	case e.notSent && e.Class == classForbidden:
		return driver.ErrRefused
	case e.notSent:
		return driver.ErrNotSent
	}
	return nil
}

// Unauthorized says the server refused the key: 401, and 403 where the key is of the installation. A key of a
// person is good after 403: it has no right to this one thing.
func (e *Error) Unauthorized() bool { return e.Class == classUnauthorized }

// SignIn says the server refused the key and named where people sign in for one (WWW-Authenticate).
func (e *Error) SignIn() bool { return e.signIn }

// Redirected says the server answered with another address.
func (e *Error) Redirected() bool { return e.Class == classRedirect }

// Private says the address leads into a network the core does not go to.
func (e *Error) Private() bool { return e.Class == classPrivate }

// NotMCP says something answered at the address, and it is no MCP server.
func (e *Error) NotMCP() bool { return e.Class == classNotMCP }

// TooBig says the server answered with more than the core reads.
func (e *Error) TooBig() bool { return e.Class == classTooBig || e.Class == classLongList }

const (
	classUnauthorized = "unauthorized"
	classForbidden    = "the key has no right to this"
	classRedirect     = "redirect refused"
	classNotMCP       = "not an MCP server"
	classTooBig       = "the answer is too big"
	classPrivate      = "a network the core does not go to"
	classLongList     = "the list of functions has no end"
)

// maxBody bounds one answer as it comes, before anything reads it whole: more than HardResultLimit, for a text in
// JSON is longer than the text.
const maxBody = 2 * HardResultLimit

// heard is what came back while one operation went on: the client of the protocol gives its errors without it.
type heard struct {
	status atomic.Int32
	tooBig atomic.Bool
}

type heardKey struct{}

// listening gives a context whose requests are heard.
func listening(ctx context.Context) (context.Context, *heard) {
	h := &heard{}
	return context.WithValue(ctx, heardKey{}, h), h
}

var errTooBig = errors.New("mcp: the answer is too big")

// bounded is the body of an answer that ends with an error after maxBody bytes.
type bounded struct {
	io.ReadCloser
	left  int64
	heard *heard
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.left <= 0 {
		if b.heard != nil {
			b.heard.tooBig.Store(true)
		}
		_ = b.Close() // nobody drains the rest of it
		return 0, errTooBig
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

// keyed is the transport of one agent's session: it puts the key on every request, so a new value of
// the secret goes out without reconnecting, and only to the origin the secret is bound to. It follows
// no redirect.
type keyed struct {
	base   http.RoundTripper
	agent  string
	header func(ctx context.Context, agent string) (name, value, origin string, err error)
	op     string
	// headers go on every request instead of header, only to the origin bound
	headers map[string]string
	bound   string
}

func (k keyed) RoundTrip(r *http.Request) (*http.Response, error) {
	origin := originOf(r.URL)
	op := k.op
	if op == "" {
		op = strings.ToLower(r.Method)
	}
	fail := func(class string, notSent bool) error {
		return &Error{Op: op, Origin: origin, Class: class, notSent: notSent}
	}
	if k.header != nil {
		name, value, want, err := k.header(r.Context(), k.agent)
		if err != nil {
			return nil, fail("no key: "+err.Error(), true)
		}
		if name != "" {
			if normalOrigin(want) != origin {
				return nil, fail("the key is bound to another origin", true)
			}
			r = r.Clone(r.Context())
			r.Header.Set(name, value)
		}
	}
	if k.headers != nil {
		if normalOrigin(k.bound) != origin {
			return nil, fail("the key is bound to another origin", true)
		}
		r = r.Clone(r.Context())
		for name, value := range k.headers {
			r.Header.Set(name, value)
		}
	}
	left, _ := r.Context().Value(callKey{}).(bool)
	resp, err := k.base.RoundTrip(r)
	if err != nil {
		return nil, fail(classify(err), notReached(err))
	}
	h, _ := r.Context().Value(heardKey{}).(*heard)
	if h != nil {
		h.status.Store(int32(resp.StatusCode))
	}
	switch {
	case resp.StatusCode == http.StatusForbidden && k.headers != nil:
		drain(resp)
		return nil, fail(classForbidden, !left)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		drain(resp)
		return nil, &Error{Op: op, Origin: origin, Class: classUnauthorized, notSent: !left, signIn: signIn(resp)}
	case resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "":
		drain(resp)
		// the key would follow to another host: the server must be named by the address it answers on
		return nil, fail(classRedirect, !left)
	}
	resp.Body = &bounded{ReadCloser: resp.Body, left: maxBody, heard: h}
	return resp, nil
}

// signIn says whether a refusal names the metadata of the resource: how a person signs in there.
func signIn(resp *http.Response) bool {
	return slices.ContainsFunc(resp.Header.Values("WWW-Authenticate"), func(v string) bool {
		return strings.Contains(strings.ToLower(v), "resource_metadata=")
	})
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// notReached says the request never left: no connection was made.
func notReached(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// classify names a transport failure without the address in it.
func classify(err error) string {
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.Is(err, netguard.ErrPrivate), errors.Is(err, netguard.ErrPort):
		return classPrivate
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &dns):
		return "host not found"
	case errors.As(err, &op) && op.Op == "dial":
		return "connection refused"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "tls failure"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	return "network failure"
}

// originOf is the normalized origin of a request address.
func originOf(u *url.URL) string {
	return normalOrigin(u.Scheme + "://" + u.Host)
}

// normalOrigin lowers scheme and host, drops a trailing dot of the host and names the port.
func normalOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[scheme]
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func parseURL(raw string) (*url.URL, error) { return url.Parse(raw) }
