package scripts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// Reasons the proxy refuses a request of a script (contracts/runner-protocol.md).
const (
	DenyMethod      = "method"
	DenyPath        = "path"
	DenyPrefix      = "prefix"
	DenyEndpoint    = "endpoint"
	DenyQuery       = "query"
	DenyRedirect    = "redirect"
	DenySecretInURL = "secret_in_url"
	DenyRequests    = "limit:requests"
	DenyResponse    = "limit:response"
	DenyTotal       = "limit:total"
	DenyTimeout     = "timeout"
	DenyUpstream    = "upstream"
	// Reasons of a request through an integration (spec 019).
	DenyOperation = "operation"
	DenyAccess    = "access"
	DenyPrivate   = "private_network"
	DenyBudget    = "budget"
)

// Constants of the proxy: a request target and its query.
const (
	maxTarget = 8 << 10
	maxQuery  = 4 << 10
	// defaultProxyTimeout is CHARTER_SCRIPTS_PROXY_TIMEOUT when a service is built without settings.
	defaultProxyTimeout = 30 * time.Second
)

// Headers a request of a script and a response of an endpoint keep; everything else is dropped.
var (
	requestHeaders  = []string{"Accept", "Accept-Language", "If-None-Match", "If-Modified-Since", "Range"}
	responseHeaders = []string{"Content-Type", "Content-Length", "Etag", "Last-Modified", "Content-Range", "Location"}
)

// NetReport is what the scripts of a call read through the core: it goes into the result of the call,
// the caller turns it into events of the journal.
type NetReport struct {
	Endpoints []NetEndpoint `json:"endpoints,omitempty"`
	Denied    []NetDenial   `json:"denied,omitempty"`
	// DeniedMore are the refusals past the first maxDenials: counted, not kept.
	DeniedMore int `json:"denied_more,omitempty"`
	// Limits are the limits of the proxy the call hit: limit:requests, limit:response, limit:total.
	Limits []string `json:"limits,omitempty"`
}

// NetEndpoint is the traffic of a call with one endpoint.
type NetEndpoint struct {
	Endpoint string `json:"endpoint"`
	Requests int    `json:"requests"`
	Bytes    int64  `json:"bytes"`
	Denied   int    `json:"denied"`
	// Statuses are the statuses the system answered, the first maxStatuses of them.
	Statuses []int `json:"statuses,omitempty"`
}

// Bounds of what a call costs the core however a script asks: the statuses and the refusals a report
// keeps, the requests served at once.
const (
	maxStatuses = 32
	maxDenials  = 32
	maxInFlight = 8
	// maxQueued bounds the requests waiting for their turn; past it a request is refused at once
	maxQueued = 256
	// unknownEndpoint stands for a name the function did not declare: a script chooses it, so it goes
	// neither into the report nor into the journal.
	unknownEndpoint = "?"
)

// NetDenial is one refused request.
type NetDenial struct {
	Endpoint string `json:"endpoint"`
	Reason   string `json:"reason"`
}

// netCall is the proxy of one call: the endpoints its function declared, the agent, the counters.
type netCall struct {
	s         *Service
	rc        *conn
	agent     access.AgentKey
	endpoints []string
	integ     *bundleIntegration
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup

	mu       sync.Mutex
	lastID   int64
	requests int
	total    int64
	report   NetReport
	stats    map[string]*NetEndpoint
	// inFlight bounds the requests served at once: each may hold an answer of a system in memory
	inFlight chan struct{}
	queued   int

	stopOnce sync.Once
	final    *NetReport
}

func (s *Service) newNet(rc *conn, agent access.AgentKey, endpoints []string, integ *bundleIntegration) *netCall {
	// what the proxy writes of the call (the requests of an access) is of the organization of the call
	ctx, cancel := context.WithCancel(tenant.With(rc.ctx, agent.Org))
	return &netCall{s: s, rc: rc, agent: agent, endpoints: endpoints, integ: integ, ctx: ctx, cancel: cancel, stats: map[string]*NetEndpoint{},
		inFlight: make(chan struct{}, maxInFlight)}
}

// take starts serving a request frame; an id that does not grow breaks the protocol.
func (n *netCall) take(f runnerproto.Frame) bool {
	n.mu.Lock()
	if f.ID <= n.lastID {
		n.mu.Unlock()
		return false
	}
	n.lastID = f.ID
	full := n.queued >= maxQueued
	if !full {
		n.queued++
	}
	n.mu.Unlock()
	if full {
		n.deny(f, DenyRequests)
		return true
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer func() {
			n.mu.Lock()
			n.queued--
			n.mu.Unlock()
		}()
		select {
		case n.inFlight <- struct{}{}:
		case <-n.ctx.Done():
			return
		}
		defer func() { <-n.inFlight }()
		n.serve(f)
	}()
	return true
}

// stop ends the requests in flight and gives the report; again – the same report.
func (n *netCall) stop() *NetReport {
	n.stopOnce.Do(func() { n.final = n.finish() })
	return n.final
}

func (n *netCall) finish() *NetReport {
	n.cancel()
	n.wg.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	names := make([]string, 0, len(n.stats))
	for name := range n.stats {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		n.report.Endpoints = append(n.report.Endpoints, *n.stats[name])
	}
	if len(n.report.Endpoints) == 0 && len(n.report.Denied) == 0 && len(n.report.Limits) == 0 && n.report.DeniedMore == 0 {
		return nil
	}
	r := n.report
	return &r
}

func (n *netCall) stat(endpoint string) *NetEndpoint {
	st := n.stats[endpoint]
	if st == nil {
		st = &NetEndpoint{Endpoint: endpoint}
		n.stats[endpoint] = st
	}
	return st
}

func (n *netCall) deny(f runnerproto.Frame, reason string) {
	name := f.Endpoint
	if !slices.Contains(n.endpoints, name) {
		name = unknownEndpoint
	}
	n.mu.Lock()
	n.stat(name).Denied++
	if len(n.report.Denied) < maxDenials {
		n.report.Denied = append(n.report.Denied, NetDenial{Endpoint: name, Reason: reason})
	} else {
		n.report.DeniedMore++
	}
	if strings.HasPrefix(reason, "limit:") {
		n.limit(reason)
	}
	n.mu.Unlock()
	_ = send(n.rc, runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Error: reason})
}

// limit records a limit of the proxy once per call; n.mu is held.
func (n *netCall) limit(name string) {
	if !slices.Contains(n.report.Limits, name) {
		n.report.Limits = append(n.report.Limits, name)
	}
}

// serve checks a request of a script, sends it with the key of the endpoint and streams the answer back.
func (n *netCall) serve(f runnerproto.Frame) {
	cfg := n.s.cfg
	if !slices.Contains(n.endpoints, f.Endpoint) {
		n.deny(f, DenyEndpoint)
		return
	}
	if n.integ != nil && f.Endpoint == n.integ.Name {
		n.serveIntegration(f)
		return
	}
	snap := n.s.live()
	e := snap.Endpoints[f.Endpoint]
	if e == nil || !e.Admits(n.agent) {
		n.deny(f, DenyEndpoint)
		return
	}
	n.mu.Lock()
	n.requests++
	over := cfg.ProxyRequests > 0 && n.requests > cfg.ProxyRequests
	n.mu.Unlock()
	if over {
		n.deny(f, DenyRequests)
		return
	}
	if reason := checkRequest(f); reason != "" {
		n.deny(f, reason)
		return
	}
	rawPath, rawQuery, _ := strings.Cut(f.Target, "?")
	path, reason := checkPath(rawPath)
	if reason == "" {
		reason = checkQuery(rawQuery)
	}
	if reason == "" && len(f.Target) > maxTarget {
		reason = DenyPath
	}
	if reason == "" && !underPrefix(path, e.Prefixes) {
		reason = DenyPrefix
	}
	if reason == "" && n.s.Masker != nil {
		if q, _ := url.QueryUnescape(rawQuery); n.s.Masker.In(n.ctx).String(f.Target) != f.Target || n.s.Masker.In(n.ctx).String(path) != path || n.s.Masker.In(n.ctx).String(q) != q {
			reason = DenySecretInURL
		}
	}
	if reason != "" {
		n.deny(f, reason)
		return
	}
	key, err := snap.EndpointKey(n.ctx, n.s.Keys, e)
	if err != nil {
		n.s.log.Warn("scripts: the key of an endpoint", "endpoint", e.Name, "err", err)
		n.deny(f, DenyUpstream)
		return
	}
	timeout := cfg.ProxyTimeout
	if timeout <= 0 {
		timeout = defaultProxyTimeout
	}
	ctx, done := context.WithTimeout(n.ctx, timeout)
	defer done()
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(f.Method), e.Origin+f.Target, nil)
	if err != nil || req.URL.Host != strings.TrimPrefix(strings.TrimPrefix(e.Origin, "https://"), "http://") {
		n.deny(f, DenyPath)
		return
	}
	for _, h := range f.Headers {
		if slices.ContainsFunc(requestHeaders, func(x string) bool { return strings.EqualFold(x, h[0]) }) && !hasControl(h[1]) {
			req.Header.Add(h[0], h[1])
		}
	}
	req.Header.Set("User-Agent", "charter-scripts")
	if key.Name != "" {
		req.Header.Set(key.Name, key.Value)
	}
	resp, err := n.s.client().Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			n.deny(f, DenyTimeout)
		} else {
			n.deny(f, DenyUpstream)
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	n.respond(f, resp, func(loc string) (string, bool) { return n.relocate(e, req.URL, loc) })
}

// respond passes an answer of a system on to the script: the headers it may see, a Location only as
// reloc gives it, within the limits of a response and of the call.
func (n *netCall) respond(f runnerproto.Frame, resp *http.Response, reloc func(string) (string, bool)) {
	cfg := n.s.cfg
	headers := [][2]string{}
	for _, name := range responseHeaders {
		for _, v := range resp.Header.Values(name) {
			if name == "Location" {
				loc, ok := reloc(v)
				if !ok {
					continue
				}
				v = loc
			}
			headers = append(headers, [2]string{name, v})
		}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" &&
		!slices.ContainsFunc(headers, func(h [2]string) bool { return h[0] == "Location" }) {
		n.deny(f, DenyRedirect)
		return
	}
	if cfg.ProxyResponse > 0 && resp.ContentLength > cfg.ProxyResponse {
		n.deny(f, DenyResponse)
		return
	}
	n.mu.Lock()
	st := n.stat(f.Endpoint)
	st.Requests++
	if len(st.Statuses) < maxStatuses {
		st.Statuses = append(st.Statuses, resp.StatusCode)
	}
	n.mu.Unlock()
	if err := send(n.rc, runnerproto.Frame{T: runnerproto.THTTPRes, ID: f.ID, Status: resp.StatusCode, Headers: headers}); err != nil {
		return
	}
	n.stream(f, resp.Body)
}

// stream sends the body in chunks within the limits of a response and of the call; past a limit the body
// is cut: the runner breaks the answer to the script.
func (n *netCall) stream(f runnerproto.Frame, body io.Reader) {
	cfg := n.s.cfg
	buf := make([]byte, runnerproto.MaxBodyChunk)
	var got int64
	for {
		k, err := io.ReadFull(body, buf)
		if k > 0 {
			got += int64(k)
			n.mu.Lock()
			n.total += int64(k)
			cut := ""
			switch {
			case cfg.ProxyResponse > 0 && got > cfg.ProxyResponse:
				cut = DenyResponse
			case cfg.ProxyTotal > 0 && n.total > cfg.ProxyTotal:
				cut = DenyTotal
			}
			if cut != "" {
				n.limit(cut)
			} else {
				n.stat(f.Endpoint).Bytes += int64(k)
			}
			n.mu.Unlock()
			if cut != "" {
				_ = send(n.rc, runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Error: cut, End: true})
				return
			}
			end := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
			if send(n.rc, runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Data: buf[:k], End: end}) != nil || end {
				return
			}
			continue
		}
		switch {
		case errors.Is(err, io.EOF):
			_ = send(n.rc, runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, End: true})
		case err != nil:
			reason := DenyUpstream
			if errors.Is(err, context.DeadlineExceeded) {
				reason = DenyTimeout
			}
			_ = send(n.rc, runnerproto.Frame{T: runnerproto.THTTPBody, ID: f.ID, Error: reason, End: true})
		}
		return
	}
}

// relocate turns a Location of the endpoint into the address a script reads it at: the same origin and a
// path under the prefixes becomes /<endpoint><path>?<query>; anything else is not passed on.
func (n *netCall) relocate(e *integration.Endpoint, base *url.URL, loc string) (string, bool) {
	u, err := base.Parse(loc)
	if err != nil {
		return "", false
	}
	origin, err := integration.Origin(u.Scheme + "://" + u.Host)
	if err != nil || origin != e.Origin {
		return "", false
	}
	target := u.EscapedPath()
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	rawPath, rawQuery, _ := strings.Cut(target, "?")
	path, reason := checkPath(rawPath)
	if reason != "" || checkQuery(rawQuery) != "" || !underPrefix(path, e.Prefixes) {
		return "", false
	}
	return "/" + e.Name + target, true
}

// checkRequest refuses a method other than GET or HEAD and a request with a body.
func checkRequest(f runnerproto.Frame) string {
	if m := strings.ToUpper(f.Method); m != http.MethodGet && m != http.MethodHead {
		return DenyMethod
	}
	for _, h := range f.Headers {
		switch {
		case strings.EqualFold(h[0], "Transfer-Encoding"):
			return DenyMethod
		case strings.EqualFold(h[0], "Content-Length") && strings.TrimSpace(h[1]) != "0":
			return DenyMethod
		}
	}
	return ""
}

// checkPath takes a path in origin form as the script wrote it and returns it decoded once, or a reason:
// no backslashes, control characters, encoded slashes, backslashes or zeros; after one decoding valid
// UTF-8, no dot segments, also with path parameters (a Java server reads "..;" as ".."), no empty
// segments but a trailing slash, nothing left that decodes again.
func checkPath(raw string) (string, string) {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\#") || hasControl(raw) || strings.Contains(raw, " ") {
		return "", DenyPath
	}
	low := strings.ToLower(raw)
	for _, bad := range []string{"%2f", "%5c", "%00"} {
		if strings.Contains(low, bad) {
			return "", DenyPath
		}
	}
	path, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(path) || hasControl(path) || strings.Contains(path, "\\") || stillEncoded(path) {
		return "", DenyPath
	}
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, s := range segs {
		if s, _, _ = strings.Cut(s, ";"); s == "." || s == ".." || (s == "" && i != len(segs)-1) {
			return "", DenyPath
		}
	}
	return path, ""
}

// checkQuery refuses a long query and control characters in it, as written and decoded.
func checkQuery(raw string) string {
	if len(raw) > maxQuery || hasControl(raw) || strings.ContainsAny(raw, " #") {
		return DenyQuery
	}
	if q, err := url.QueryUnescape(raw); err != nil || hasControl(q) {
		return DenyQuery
	}
	return ""
}

// underPrefix says whether a decoded path is under a prefix at the boundary of a segment: /api lets in
// /api and /api/x, not /apix.
func underPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		switch {
		case p == "/":
			return true
		case strings.HasSuffix(p, "/") && strings.HasPrefix(path, p):
			return true
		case path == p || strings.HasPrefix(path, p+"/"):
			return true
		}
	}
	return false
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// stillEncoded says whether a decoded path still has %XX: a double encoding.
func stillEncoded(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' && isHex(s[i+1]) && isHex(s[i+2]) {
			return true
		}
	}
	return false
}

func isHex(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

// client is the HTTP client of the proxy: it never follows a redirect, the script decides.
func (s *Service) client() *http.Client {
	s.httpOnce.Do(func() {
		if s.HTTP == nil {
			s.HTTP = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
		}
		c := *s.HTTP
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		s.httpClient = &c
	})
	return s.httpClient
}

// netEvents turn the report of a call into events of the journal.
func netEvents(r *NetReport) []tools.ScriptEvent {
	if r == nil {
		return nil
	}
	var out []tools.ScriptEvent
	for _, d := range r.Denied {
		out = append(out, tools.ScriptEvent{Kind: tools.EventScriptDenied, Data: map[string]any{"endpoint": d.Endpoint, "reason": d.Reason}})
	}
	if r.DeniedMore > 0 {
		out = append(out, tools.ScriptEvent{Kind: tools.EventScriptDenied, Data: map[string]any{"reason": "more", "count": r.DeniedMore}})
	}
	for _, l := range r.Limits {
		out = append(out, tools.ScriptEvent{Kind: tools.EventScriptLimit, Data: map[string]any{"limit": l}})
	}
	for _, e := range r.Endpoints {
		out = append(out, tools.ScriptEvent{Kind: tools.EventScriptNet,
			Data: map[string]any{"endpoint": e.Endpoint, "requests": e.Requests, "bytes": e.Bytes, "denied": e.Denied, "statuses": e.Statuses}})
	}
	return out
}
