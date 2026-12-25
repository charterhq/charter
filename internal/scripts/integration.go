package scripts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/secret"
)

// maxRetryAfter bounds the wait for one repeat of a request a system answered 429 or 503.
const maxRetryAfter = 3 * time.Second

// serveIntegration checks a request of a script through an integration and sends it with the access of
// the owner: only the access the caller checked, only GET and HEAD, only under the prefixes of the
// operations of the version, only to the origin the owner entered, within the budget of the access.
// The key goes into a header, the query or the base of the path; the script and the journal never see it.
func (n *netCall) serveIntegration(f runnerproto.Frame) {
	cfg, in := n.s.cfg, n.integ
	snap := n.s.live()
	a := snap.IntegrationAccessOf(n.agent, in.Name)
	if a == nil || a.ID != in.AccessID || a.State != "ok" || a.OpsDigest != in.OpsDigest || !integration.SameAuth(a.Auth, in.Auth) {
		n.deny(f, DenyAccess)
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
	if reason == "" && !underPrefix(path, in.Prefixes) {
		reason = DenyOperation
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
	put, secrets, err := n.putOf(a)
	if err != nil {
		n.s.log.Warn("scripts: the access of an integration", "integration", in.Name, "err", err)
		n.deny(f, DenyAccess)
		return
	}
	target := a.Origin + put.Base + rawPath
	query := rawQuery
	if put.Param != "" {
		if query != "" {
			query += "&"
		}
		query += url.QueryEscape(put.Param) + "=" + url.QueryEscape(put.ParamValue)
	}
	if query != "" {
		target += "?" + query
	}
	timeout := cfg.ProxyTimeout
	if timeout <= 0 {
		timeout = defaultProxyTimeout
	}
	ctx, done := context.WithTimeout(n.ctx, timeout)
	defer done()
	client := n.s.guarded(snap.Owners)
	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		if !n.s.budget().Take(a.Org, a.ID) {
			n.deny(f, DenyBudget)
			return
		}
		req, err := http.NewRequestWithContext(ctx, strings.ToUpper(f.Method), target, nil)
		if err != nil {
			n.deny(f, DenyPath)
			return
		}
		for _, h := range f.Headers {
			// no Range: a cut through a key the system echoes would leave no whole key to hide
			if strings.EqualFold(h[0], "Range") {
				continue
			}
			if slices.ContainsFunc(requestHeaders, func(x string) bool { return strings.EqualFold(x, h[0]) }) && !hasControl(h[1]) {
				req.Header.Add(h[0], h[1])
			}
		}
		req.Header.Set("User-Agent", "charter-scripts")
		if put.Header != "" {
			req.Header.Set(put.Header, put.Value)
		}
		resp, err = client.Do(req)
		if err != nil {
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				n.deny(f, DenyTimeout)
			case errors.Is(err, netguard.ErrPrivate), errors.Is(err, netguard.ErrPort):
				n.deny(f, DenyPrivate)
			default:
				n.deny(f, DenyUpstream)
			}
			return
		}
		wait, again := retryAfter(resp)
		if !again || attempt == 1 {
			break
		}
		_ = resp.Body.Close()
		select {
		case <-ctx.Done():
			n.deny(f, DenyTimeout)
			return
		case <-time.After(wait):
		}
	}
	defer func() { _ = resp.Body.Close() }()
	// what the core put into the request, whole: a header of basic is base64 of the user and the key
	if put.Value != "" {
		secrets = append(secrets, put.Value)
		if _, cred, ok := strings.Cut(put.Value, " "); ok {
			secrets = append(secrets, cred)
		}
	}
	forms := keyForms(secrets)
	if !hideKeys(resp, forms, cfg.ProxyResponse) {
		n.deny(f, DenyResponse)
		return
	}
	base := resp.Request.URL
	n.respond(f, resp, func(loc string) (string, bool) {
		target, ok := n.relocateIntegration(a, put.Base, base, loc)
		if ok && slices.ContainsFunc(forms, func(k string) bool { return strings.Contains(target, k) }) {
			return "", false // a key under another name or in the path stays with the system
		}
		return target, ok
	})
}

// putOf reads the secret fields of an access and builds what goes into a request; the values come back
// too, to hide them in the answer.
func (n *netCall) putOf(a *integration.IntegrationAccess) (integration.Put, []string, error) {
	secrets := map[string]string{}
	var values []string
	for _, field := range a.SecretFields() {
		r, err := secret.ParseRef(a.SecretRef(field))
		if err != nil {
			return integration.Put{}, nil, err
		}
		v, err := n.s.Keys.Value(n.ctx, r)
		if err != nil {
			return integration.Put{}, nil, err
		}
		secrets[field] = v
		values = append(values, v)
	}
	p, err := a.Put(secrets)
	return p, values, err
}

// hideKeys reads the answer of a system whole, within the limit of a response, and cuts the values of
// the keys out of it, as written and URL-encoded: a system echoes the address of a request back in a
// redirect page, a "next" link or an error, and with a key in the path or the query the address holds
// the key. false – the answer is over the limit.
func hideKeys(resp *http.Response, forms []string, limit int64) bool {
	if limit <= 0 {
		limit = 32 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return err != nil // a broken body goes on as it is: the stream ends with the error
	}
	for _, form := range forms {
		body = bytes.ReplaceAll(body, []byte(form), []byte("[hidden]"))
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	if resp.Header.Get("Content-Length") != "" {
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	return true
}

// keyForms are the ways a system may write a key back: as it is, URL-encoded, in a JSON string (with
// and without an escaped slash), in HTML. Short values are left: they would cut ordinary text.
func keyForms(secrets []string) []string {
	var out []string
	for _, v := range secrets {
		if len(v) < 4 {
			continue
		}
		j, _ := json.Marshal(v)
		js := strings.Trim(string(j), `"`)
		for _, form := range []string{v, url.PathEscape(v), url.QueryEscape(v), js, strings.ReplaceAll(js, "/", `\/`), html.EscapeString(v)} {
			if !slices.Contains(out, form) {
				out = append(out, form)
			}
		}
	}
	// the longest first: a form inside another is cut after it
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// relocateIntegration turns a Location of a system into the address a script reads it at: the same
// origin, under the base of the access, then under the prefixes; anything else is not passed on, so a
// script never learns the base that holds a key.
func (n *netCall) relocateIntegration(a *integration.IntegrationAccess, putBase string, base *url.URL, loc string) (string, bool) {
	u, err := base.Parse(loc)
	if err != nil {
		return "", false
	}
	if originOf(u) != a.Origin {
		return "", false
	}
	p := u.EscapedPath()
	if putBase != "" {
		if !strings.HasPrefix(p, putBase+"/") {
			return "", false
		}
		p = strings.TrimPrefix(p, putBase)
	}
	path, reason := checkPath(p)
	q := u.Query()
	for k := range q {
		if k == authParam(a) {
			q.Del(k)
		}
	}
	rawQuery := q.Encode()
	if reason != "" || checkQuery(rawQuery) != "" || !underPrefix(path, n.integ.Prefixes) {
		return "", false
	}
	target := "/" + n.integ.Name + p
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	return target, true
}

func authParam(a *integration.IntegrationAccess) string {
	var auth integration.AccessAuth
	_ = json.Unmarshal(a.Auth, &auth)
	return auth.Param
}

// originOf is the origin of an address in the form an access keeps: scheme://host, the port only when
// it is not the default one.
func originOf(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}

// retryAfter says whether a 429 or 503 is worth one repeat and after how long: only a short wait.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After")))
	if err != nil || s < 0 || time.Duration(s)*time.Second > maxRetryAfter {
		return 0, false
	}
	return time.Duration(s) * time.Second, true
}

// guarded is the client of integrations for the policy of the installation, one per policy.
func (s *Service) guarded(o integration.Owners) *http.Client {
	key, _ := json.Marshal([]any{o.PrivateNetworks, o.Ports, o.AllowHTTP})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guards == nil {
		s.guards = map[string]*http.Client{}
	}
	c := s.guards[string(key)]
	if c == nil {
		c = netguard.Policy{PrivateNetworks: o.PrivateNetworks, Ports: o.Ports, AllowHTTP: o.AllowHTTP}.Client(0, nil)
		s.guards[string(key)] = c
	}
	return c
}

// budget is the counter of requests of accesses of this replica: the one of the installation, else its own.
func (s *Service) budget() *budget.Budget {
	s.budgetOnce.Do(func() {
		if s.Budget == nil {
			s.Budget = budget.New(s.pool, s.Core, s.AccessRate, s.log)
		}
	})
	return s.Budget
}
