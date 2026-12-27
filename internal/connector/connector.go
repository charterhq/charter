// Package connector is the client of a system the core reaches by itself: the requests of its functions are data of
// the installation (integration.SystemRequest), the key and the address are of one connection. It answers as the
// client of an MCP server does (tools.Backend), so what an owner agreed to, who approves a change and what is
// written about it are the same for both.
package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
)

// maxAnswer bounds what is read of an answer.
const maxAnswer = 4 << 20

// maxWait bounds the wait for one repeat of a read a system asked to send later.
const maxWait = 3 * time.Second

// Backend sends the requests of the functions of one system for one connection.
type Backend struct {
	sys     *integration.System
	base    string
	headers map[string]string
	client  *http.Client
}

// Error is a request that failed; its text names no address and no key.
type Error struct {
	Class string
	// Kind says what failed for whoever tells of it by a word, Status what the system answered; 0 – nothing.
	Kind     string
	Status   int
	refused  bool
	notSent  bool
	rejected bool
}

func (e *Error) Error() string      { return e.Class }
func (e *Error) Unauthorized() bool { return e.refused }

// Unwrap says what the failure means for a change: it never left, or the system said no.
func (e *Error) Unwrap() error {
	switch {
	case e.notSent:
		return driver.ErrNotSent
	case e.rejected:
		return driver.ErrRefused
	}
	return nil
}

// Kinds of Error.
const (
	KindStatus      = "status"      // the system answered an error
	KindTimeout     = "timeout"     // no answer in time
	KindUnreachable = "unreachable" // no connection, or it broke
	KindAddress     = "address"     // the core does not go there
	KindLimit       = "limit"       // the answer is too large or cut
	KindJSON        = "json"        // the answer is no JSON
	KindAnswer      = "answer"      // the description does not fit it
	KindArguments   = "arguments"   // no request can be made
)

// Reading is an answer with what the agent does not see of it.
type Reading struct {
	Answer json.RawMessage
	Notice integration.Notice
	Status int
	// Doc is what the system sent, before the fields were taken out of it.
	Doc any
}

// Address checks an address an owner entered: a name with https and no private network behind it. The address keeps
// its path, a system may live under one.
func Address(ctx context.Context, p netguard.Policy, r *net.Resolver, raw string) (string, error) {
	origin, host, err := p.Origin(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != u.Path || strings.Contains(u.Path, "//") ||
		slices.ContainsFunc(strings.Split(u.Path, "/"), func(s string) bool { return s == "." || s == ".." }) {
		return "", errors.New("the address is only where the system is, without a page of it")
	}
	if err := p.Resolve(ctx, r, host); err != nil {
		return "", err
	}
	return origin + strings.TrimRight(u.Path, "/"), nil
}

// PolicyOf is where the core may connect for a connection: an address the platform named is reached wherever it is,
// one an owner entered only as the installation lets owners.
func PolicyOf(y *integration.System, o integration.Owners, address string) netguard.Policy {
	p := netguard.Policy{PrivateNetworks: o.PrivateNetworks, Ports: o.Ports, AllowHTTP: o.AllowHTTP}
	if slices.Contains(y.Addresses, address) {
		p.PrivateNetworks = []string{"0.0.0.0/0", "::/0"}
		if u, err := url.Parse(address); err == nil {
			if n, err := strconv.Atoi(u.Port()); err == nil {
				p.Ports = append(slices.Clone(p.Ports), n)
			}
		}
	}
	return p
}

// Reachable says whether the installation lets owners have the address: one the platform named always, any other by
// the domains it lets and denies.
func Reachable(y *integration.System, o integration.Owners, address string) bool {
	return y.AddressAllowed(o, address)
}

// New is a client of the system at the address with the headers of a key.
func New(y *integration.System, address string, headers map[string]string, client *http.Client) (*Backend, error) {
	if address == "" || client == nil {
		return nil, errors.New("connector: no address of the system")
	}
	return &Backend{sys: y, base: strings.TrimRight(address, "/"), headers: headers, client: client}, nil
}

// List are the functions of the system as the installation describes them.
func (b *Backend) List(context.Context, string) ([]driver.ToolDef, error) {
	var out []driver.ToolDef
	for _, n := range b.sys.FunctionNames() {
		if f := b.sys.Functions[n]; f.Request != nil {
			words := f.Description
			if b.tells(f) {
				words += "\n" + integration.NoticeWords
			}
			out = append(out, driver.ToolDef{Name: n, Description: words, InputSchema: f.Schema, ReadOnlyHint: f.Effect == integration.EffectRead})
		}
	}
	return out, nil
}

// tells says whether an answer of the function may have a notice. Only what a package describes: nobody has checked it
// against the system, while a field of a system of the installation may be of one kind of it and absent in another.
func (b *Backend) tells(f integration.SystemFunction) bool {
	return b.sys.Owner == integration.OwnerPackage && f.Effect == integration.EffectRead && len(f.Answer) > 0
}

// Call sends the request of a function. A change goes once, whatever comes back. A read a system asks to send later is
// repeated once.
func (b *Backend) Call(ctx context.Context, _, function string, args json.RawMessage) (json.RawMessage, error) {
	r, err := b.call(ctx, function, args)
	return r.Answer, err
}

// Read is Call of a function that reads, with what the system sent; any other is not sent.
func (b *Backend) Read(ctx context.Context, function string, args json.RawMessage) (Reading, error) {
	if f, ok := b.sys.Functions[function]; ok && (f.Effect != integration.EffectRead || f.Request == nil || f.Request.Method != http.MethodGet) {
		return Reading{}, &Error{Class: function + " does not only read", Kind: KindArguments, notSent: true}
	}
	return b.call(ctx, function, args)
}

func (b *Backend) call(ctx context.Context, function string, args json.RawMessage) (Reading, error) {
	f, ok := b.sys.Functions[function]
	if !ok || f.Request == nil {
		return Reading{}, &driver.ToolError{Text: "the system has no function " + function}
	}
	target, body, err := f.Request.Make(args)
	if err != nil {
		return Reading{}, &Error{Class: err.Error(), Kind: KindArguments, notSent: false, rejected: true}
	}
	change := f.Effect != integration.EffectRead || driver.IsAtMostOnce(ctx)
	for attempt := 0; ; attempt++ {
		res, wait, err := b.send(ctx, f, target, body, change)
		if wait <= 0 || change || attempt > 0 {
			return res, err
		}
		select {
		case <-ctx.Done():
			return Reading{}, &Error{Class: "timeout", Kind: KindTimeout}
		case <-time.After(wait):
		}
	}
}

func (b *Backend) send(ctx context.Context, f integration.SystemFunction, target string, body []byte, change bool) (Reading, time.Duration, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, f.Request.Method, b.base+target, rd)
	if err != nil {
		return Reading{}, 0, &Error{Class: "the arguments make no request", Kind: KindArguments, rejected: true}
	}
	if change {
		req.GetBody = nil // the transport never sends a change again by itself
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "charter")
	for k, v := range b.headers {
		req.Header.Set(k, v)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return Reading{}, 0, failure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	st := resp.StatusCode
	switch {
	case st == http.StatusUnauthorized:
		return Reading{}, 0, &Error{Class: "the system refused the key", Kind: KindStatus, Status: st, refused: true, rejected: true}
	case st == http.StatusTooManyRequests || st == http.StatusServiceUnavailable && !change:
		e := &Error{Class: fmt.Sprintf("the system asks to come later (%d)", st), Kind: KindStatus, Status: st, rejected: true}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && time.Duration(s)*time.Second <= maxWait {
			return Reading{}, max(time.Duration(s)*time.Second, 100*time.Millisecond), e
		}
		return Reading{}, 0, e
	case st >= 400 && st < 500 && st != http.StatusRequestTimeout:
		return Reading{}, 0, &Error{Class: fmt.Sprintf("the system answered %d%s", st, words(raw)), Kind: KindStatus, Status: st, rejected: true}
	case st < 200 || st >= 300:
		// a redirect is not followed, the key would go elsewhere; 5xx and 408 may come after the work was done
		return Reading{}, 0, &Error{Class: fmt.Sprintf("the system answered %d%s", st, words(raw)), Kind: KindStatus, Status: st}
	case rerr != nil && change:
		return Reading{}, 0, &Error{Class: "the answer of the system is cut", Kind: KindLimit, Status: st}
	case rerr != nil || len(raw) > maxAnswer:
		return Reading{}, 0, &Error{Class: "the answer of the system is too large or cut", Kind: KindLimit, Status: st}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Reading{Answer: json.RawMessage(fmt.Sprintf(`{"status":%d}`, st)), Status: st}, 0, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		// a page of a proxy says 200 as well: for a change that is an outcome nobody knows
		return Reading{}, 0, &Error{Class: "the answer of the system is not JSON", Kind: KindJSON, Status: st}
	}
	picked, notice, err := integration.PickAnswer(f.Answer, doc)
	if err != nil && change {
		return Reading{Answer: json.RawMessage(fmt.Sprintf(`{"status":%d}`, st)), Status: st}, 0, nil // the change is made, only its answer is not read
	}
	if err != nil {
		return Reading{}, 0, &Error{Class: "the description of the system does not fit its answer: " + err.Error(), Kind: KindAnswer, Status: st}
	}
	if m, ok := picked.(map[string]any); ok && b.tells(f) && (notice.Absent != nil || notice.Ambiguous != nil) {
		m[integration.NoticeField] = notice
	}
	out, err := json.Marshal(picked)
	return Reading{Answer: out, Notice: notice, Status: st, Doc: doc}, 0, err
}

// Close ends the connections kept open.
func (b *Backend) Close() error {
	b.client.CloseIdleConnections()
	return nil
}

// failure names what happened to a request without its address.
func failure(ctx context.Context, err error) error {
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case errors.Is(err, netguard.ErrPrivate), errors.Is(err, netguard.ErrPort):
		return &Error{Class: "the address of the system leads where the core does not go", Kind: KindAddress, notSent: true}
	case errors.As(err, &dns):
		return &Error{Class: "the address of the system is not found", Kind: KindUnreachable, notSent: true}
	case errors.As(err, &op) && op.Op == "dial":
		return &Error{Class: "no connection to the system", Kind: KindUnreachable, notSent: true}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &Error{Class: "no answer of the system in time", Kind: KindTimeout}
	}
	return &Error{Class: "the connection to the system broke", Kind: KindUnreachable}
}

// words are what a system says of an error, short: the texts of a document, else its first words.
func words(raw []byte) string {
	var doc any
	var out []string
	if json.Unmarshal(raw, &doc) == nil {
		var walk func(v any)
		walk = func(v any) {
			switch x := v.(type) {
			case string:
				if x = strings.TrimSpace(x); x != "" && len(out) < 5 && len(x) < 500 {
					out = append(out, x)
				}
			case []any:
				for _, el := range x {
					walk(el)
				}
			case map[string]any:
				keys := make([]string, 0, len(x))
				for k := range x {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for _, k := range keys {
					walk(x[k])
				}
			}
		}
		walk(doc)
	}
	if len(out) == 0 {
		return ""
	}
	return ": " + strings.Join(out, "; ")
}
