package connector_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
)

type seen struct{ method, uri, body, auth string }

// fake is a system that answers with a status and a body and remembers what came.
func fake(t *testing.T, status int, answer string) (*httptest.Server, *[]seen) {
	t.Helper()
	got := &[]seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = append(*got, seen{r.Method, r.RequestURI, string(b), r.Header.Get("Authorization")})
		if status == 302 {
			w.Header().Set("Location", "https://evil.example.com/")
		}
		if status == 0 {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func system(fns map[string]integration.SystemFunction) *integration.System {
	return &integration.System{Name: "tracker", Title: "Tracker", Functions: fns}
}

var assign = integration.SystemFunction{Effect: integration.EffectChange, Schema: json.RawMessage(`{"type":"object"}`), Request: &integration.SystemRequest{Method: "PUT",
	Path: "/api/issue/{key}", Body: map[string]any{"fields": map[string]any{"assignee": map[string]any{"name": "{who}"}},
		"update": map[string]any{"comment": []any{map[string]any{"add": map[string]any{"body": "{comment}"}}}}}}}

func back(t *testing.T, srv *httptest.Server, fns map[string]integration.SystemFunction) *connector.Backend {
	t.Helper()
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // as the client of netguard
	b, err := connector.New(system(fns), srv.URL+"/base", map[string]string{"Authorization": "Bearer key-0123456789"}, c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The arguments go into the request whole: a path cannot be climbed out of, a value keeps its type, and what was
// not given leaves nothing behind.
func TestRequest(t *testing.T) {
	srv, got := fake(t, 204, "")
	b := back(t, srv, map[string]integration.SystemFunction{"assign": assign})
	out, err := b.Call(driver.AtMostOnce(context.Background()), "", "assign", json.RawMessage(`{"key":"OPS-1","who":"jane\"}, {\"x\":1","comment":"because"}`))
	if err != nil || string(out) != `{"status":204}` {
		t.Fatalf("%s %v", out, err)
	}
	want := `{"fields":{"assignee":{"name":"jane\"}, {\"x\":1"}},"update":{"comment":[{"add":{"body":"because"}}]}}`
	if g := (*got)[0]; g.method != "PUT" || g.uri != "/base/api/issue/OPS-1" || g.body != want || g.auth != "Bearer key-0123456789" {
		t.Errorf("%+v", g)
	}
	if _, err := b.Call(context.Background(), "", "assign", json.RawMessage(`{"key":"../../admin?x=1#y","who":12345678901234567890}`)); err != nil {
		t.Fatal(err)
	}
	if g := (*got)[1]; g.uri != "/base/api/issue/..%2F..%2Fadmin%3Fx=1%23y" || g.body != `{"fields":{"assignee":{"name":12345678901234567890}}}` {
		t.Errorf("%+v", g)
	}
	for _, bad := range []string{`{"who":"jane"}`, `{"key":"","who":"x"}`, `{"key":"..","who":"x"}`, `{"key":"a\nb","who":"x"}`, `{"key":{"a":1},"who":"x"}`, `[]`} {
		if _, err := b.Call(context.Background(), "", "assign", json.RawMessage(bad)); err == nil || len(*got) != 2 {
			t.Errorf("%s made a request: %v", bad, err)
		}
	}
}

// What a status says of a change: it is done, the system said no, or nobody knows. Nothing is sent twice.
func TestOutcomes(t *testing.T) {
	for name, tc := range map[string]struct {
		status                    int
		done, refused, notSent, u bool
	}{
		"ok": {status: 201, done: true}, "no such issue": {status: 404, refused: true}, "no right": {status: 403, refused: true},
		"key": {status: 401, refused: true, u: true}, "later": {status: 429, refused: true},
		"redirect": {status: 302}, "timeout": {status: 408}, "broken": {status: 502}, "stopped": {status: 503}, "cut": {status: 0},
	} {
		srv, got := fake(t, tc.status, `{"errorMessages":["no such person"],"errors":{}}`)
		b := back(t, srv, map[string]integration.SystemFunction{"assign": assign})
		_, err := b.Call(driver.AtMostOnce(context.Background()), "", "assign", json.RawMessage(`{"key":"OPS-1","who":"jane"}`))
		srv.Close() // waits for the server: a cut connection comes back before what came is safe to read
		var u driver.Unauthorized
		if (err == nil) != tc.done || errors.Is(err, driver.ErrRefused) != tc.refused || errors.Is(err, driver.ErrNotSent) || errors.As(err, &u) && u.Unauthorized() != tc.u || len(*got) != 1 {
			t.Errorf("%s: %v, %d requests", name, err, len(*got))
		}
		if tc.status == 404 && !strings.Contains(err.Error(), "no such person") {
			t.Errorf("the words of the system are lost: %v", err)
		}
		if err != nil && (strings.Contains(err.Error(), "key-0123") || strings.Contains(err.Error(), srv.URL)) {
			t.Errorf("%s: the key or the address is in the error: %v", name, err)
		}
	}
	srv, _ := fake(t, 200, "")
	b := back(t, srv, map[string]integration.SystemFunction{"assign": assign})
	srv.Close()
	if _, err := b.Call(driver.AtMostOnce(context.Background()), "", "assign", json.RawMessage(`{"key":"OPS-1","who":"jane"}`)); !errors.Is(err, driver.ErrNotSent) {
		t.Errorf("no connection: %v", err)
	}
}

// A page of a proxy in front of the system answers 200 to anything: a change is not done by it.
func TestPageForAnswer(t *testing.T) {
	srv, _ := fake(t, 200, "<html>Sign in</html>")
	b := back(t, srv, map[string]integration.SystemFunction{"assign": assign})
	if out, err := b.Call(driver.AtMostOnce(context.Background()), "", "assign", json.RawMessage(`{"key":"OPS-1","who":"jane"}`)); err == nil || errors.Is(err, driver.ErrNotSent) || errors.Is(err, driver.ErrRefused) {
		t.Fatalf("%s %v", out, err)
	}
}

// A read gives only the fields the installation named.
func TestAnswer(t *testing.T) {
	srv, got := fake(t, 200, `{"key":"OPS-1","fields":{"summary":"disk","secret":"x","labels":["a","b"],"assignee":null}}`)
	b := back(t, srv, map[string]integration.SystemFunction{"get": {Effect: "read", Request: &integration.SystemRequest{Method: "GET", Path: "/issue/{key}", Query: map[string]string{"fields": "summary", "q": "{q}"}},
		Answer: map[string]integration.AnswerField{"summary": {Path: "$.fields.summary"}, "labels": {Path: "$.fields.labels[*]", List: true}, "assignee": {Path: "$.fields.assignee.name"}}}})
	out, err := b.Call(context.Background(), "", "get", json.RawMessage(`{"key":"OPS-1"}`))
	if err != nil || string(out) != `{"labels":["a","b"],"summary":"disk"}` || (*got)[0].uri != "/base/issue/OPS-1?fields=summary" {
		t.Fatalf("%s %v %+v", out, err, *got)
	}
}

// What a system stopped to give is named in the answer, and the model knows the word; only for a system a package
// describes, and only when there is something to say.
func TestNotice(t *testing.T) {
	ctx := context.Background()
	deals := map[string]integration.SystemFunction{"deals": {Effect: "read", Description: "Deals", Request: &integration.SystemRequest{Method: "GET", Path: "/deals"},
		Answer: map[string]integration.AnswerField{"deals": {Path: "$.items[*]", Fields: map[string]integration.AnswerField{"id": {Path: "$.id"}, "sum": {Path: "$.sum"}}}}}}
	for _, tc := range []struct{ owner, answer, want string }{
		{integration.OwnerPackage, `{"items":[{"id":1,"sum":null}]}`, `{"deals":[{"id":1,"sum":null}]}`},
		{integration.OwnerPackage, `{"items":[]}`, `{"deals":[]}`},
		{integration.OwnerPackage, `{"items":[{"id":1}]}`, `{"_charter":{"absent":["deals.sum"]},"deals":[{"id":1}]}`},
		{integration.OwnerPackage, `{"rows":[{"id":1}]}`, `{"_charter":{"absent":["deals"]},"deals":[]}`},
		{integration.OwnerFile, `{"rows":[{"id":1}]}`, `{"deals":[]}`},
	} {
		srv, _ := fake(t, 200, tc.answer)
		y := system(deals)
		y.Owner = tc.owner
		b, err := connector.New(y, srv.URL, nil, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		out, err := b.Call(ctx, "", "deals", json.RawMessage(`{}`))
		if err != nil || string(out) != tc.want {
			t.Errorf("%s %s: %s %v, want %s", tc.owner, tc.answer, out, err, tc.want)
		}
		if l, _ := b.List(ctx, ""); strings.Contains(l[0].Description, integration.NoticeField) != (tc.owner == integration.OwnerPackage) {
			t.Errorf("%s: %q", tc.owner, l[0].Description)
		}
	}
	srv, _ := fake(t, 200, `{"items":[[1]]}`)
	if _, err := back(t, srv, deals).Call(ctx, "", "deals", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "add [*]") {
		t.Errorf("records that are lists: %v", err)
	}
}

// An address an owner enters: a name with https, no private network, the path kept.
func TestAddress(t *testing.T) {
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	for _, bad := range []string{"http://tracker.example.com", "https://10.0.0.1", "https://user:pw@tracker.example.com", "https://localhost", "https://tracker.example.com:8443", "https://localhost/../x", "https://localhost?x=1", "tracker"} {
		if a, err := connector.Address(ctx, netguard.Policy{}, nil, bad); err == nil {
			t.Errorf("%s is taken as %s", bad, a)
		}
	}
	if a, err := connector.Address(ctx, netguard.Policy{PrivateNetworks: []string{"127.0.0.0/8", "::1/128"}}, nil, "https://localhost/jira/"); err != nil || a != "https://localhost/jira" {
		t.Errorf("%s %v", a, err)
	}
	y := &integration.System{OwnAddress: true, Addresses: []string{"https://tracker.corp.example.com:8443"}}
	if p := connector.PolicyOf(y, integration.Owners{}, "https://tracker.corp.example.com:8443"); !p.PortAllowed("https", 8443) || len(p.PrivateNetworks) == 0 {
		t.Error("an address of the platform is not reached")
	}
	if o := (integration.Owners{HostsDeny: []string{"corp.example.com"}}); !connector.Reachable(y, o, y.Addresses[0]) || connector.Reachable(y, o, "https://x.corp.example.com") || !connector.Reachable(y, o, "https://ok.example.com") {
		t.Error("the domains of the installation")
	}
	if p := connector.PolicyOf(y, integration.Owners{}, "https://evil.example.com"); p.PortAllowed("https", 8443) || len(p.PrivateNetworks) != 0 {
		t.Error("an address of an owner is reached as one of the platform")
	}
}
