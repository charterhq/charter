package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccountsCmd(t *testing.T) {
	const list = `{"accounts":[
	 {"id":"11111111-1111-1111-1111-111111111111","username":"platform","service":true,"platform":true,"agents":3},
	 {"id":"22222222-2222-2222-2222-222222222222","username":"bob","name":"Bob","email":"bob@example.com",
	  "last_login_at":"2026-10-01T10:00:00Z","idle_days":70,"platform":true,"platform_source":"core"},
	 {"id":"33333333-3333-3333-3333-333333333333","username":"alice","last_login_at":"2026-12-09T10:00:00Z","idle_days":1},
	 {"id":"44444444-4444-4444-4444-444444444444","username":"alice","last_login_at":"2026-12-09T10:00:00Z","idle_days":1}]}`
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(list))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv("CHARTER_URL", srv.URL)
	t.Setenv("CHARTER_TOKEN", "t")
	run := func(args ...string) (int, string, string) {
		var out, errw bytes.Buffer
		code := accountsCmd(args, &out, &errw)
		return code, out.String(), errw.String()
	}
	code, out, _ := run("list")
	if code != 0 || !strings.Contains(out, "(idle 70 days)") || strings.Count(out, "idle") != 1 || !strings.Contains(out, "service") {
		t.Fatalf("list: %d\n%s", code, out)
	}
	// a username is never taken where rights are given: someone else may hold it at the provider
	calls = nil
	if code, _, errw := run("platform", "bob"); code != 1 || !strings.Contains(errw, "not an account id") || len(calls) != 0 {
		t.Fatalf("grant by name: %d %s %v", code, errw, calls)
	}
	if code, _, _ := run("platform", "22222222-2222-2222-2222-222222222222"); code != 0 ||
		calls[0] != "PUT /v1/accounts/22222222-2222-2222-2222-222222222222/platform" {
		t.Fatalf("grant by id: %d %v", code, calls)
	}
	calls = nil
	if code, _, _ := run("platform", "22222222-2222-2222-2222-222222222222", "--revoke"); code != 0 ||
		len(calls) != 1 || calls[0] != "DELETE /v1/accounts/22222222-2222-2222-2222-222222222222/platform" {
		t.Fatalf("revoke by id: %d %v", code, calls)
	}
	calls = nil
	var out2, errw2 bytes.Buffer
	if code := agentsCmd([]string{"transfer", "b-demo", "bob"}, &out2, &errw2); code != 1 || len(calls) != 0 {
		t.Fatalf("transfer by name: %d %v", code, calls)
	}
	if code := agentsCmd([]string{"transfer", "b-demo", "22222222-2222-2222-2222-222222222222"}, &out2, &errw2); code != 0 ||
		calls[0] != "POST /v1/agents/b-demo/transfer" || !strings.Contains(out2.String(), "22222222") {
		t.Fatalf("transfer: %d %s %v", code, errw2.String(), calls)
	}
}

func TestTokensCmd(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{"token":"kestra","agents":["a-demo"]}`))
	}))
	defer srv.Close()
	t.Setenv("CHARTER_URL", srv.URL)
	t.Setenv("CHARTER_TOKEN", "t")
	var out, errw bytes.Buffer
	if code := tokensCmd([]string{"agents", "kestra", "--add", "a-demo", "--remove", "b-demo"}, &out, &errw); code != 0 ||
		strings.Join(calls, ",") != "PUT /v1/tokens/kestra/agents/a-demo,DELETE /v1/tokens/kestra/agents/b-demo,GET /v1/tokens/kestra/agents" ||
		out.String() != "a-demo\n" {
		t.Fatalf("%d %v %q %s", code, calls, out.String(), errw.String())
	}
	calls = nil
	if code := tokensCmd([]string{"owner", "ci", "22222222-2222-2222-2222-222222222222"}, &out, &errw); code != 0 || calls[0] != "PUT /v1/tokens/ci/owner" {
		t.Fatalf("owner: %d %v", code, calls)
	}
	if code := tokensCmd([]string{"owner", "ci", "bob"}, &out, &errw); code != 2 {
		t.Fatalf("owner by name: %d", code)
	}
	if code := tokensCmd([]string{"owner", "ci", "--clear"}, &out, &errw); code != 0 || calls[1] != "DELETE /v1/tokens/ci/owner" {
		t.Fatalf("clear: %d %v", code, calls)
	}
	if code := tokensCmd([]string{"agents", "kestra", "--add"}, &out, &errw); code != 2 {
		t.Fatalf("a flag without an agent: %d", code)
	}
}

func TestAgentsLive(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(b))
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"agents":[{"name":"a","connections":[{"name":"c","pending":["actions"]}]},{"name":"b","connections":[{"name":"c","pending":[]}]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"effective":"active","pending":[],"cancelled_waits":2}`))
	}))
	defer srv.Close()
	t.Setenv("CHARTER_URL", srv.URL)
	t.Setenv("CHARTER_TOKEN", "t")
	var out, errw bytes.Buffer
	if code := agentsCmd([]string{"live", "a", "c", "--version", "1.2.0", "--mode", "shadow", "--reply-redirect"}, &out, &errw); code != 0 ||
		calls[0] != `PUT /v1/agents/a/connections/c/live {"mode":"shadow","reply_redirect":true,"version":"1.2.0"}` {
		t.Fatalf("grant: %d %v %s", code, calls, errw.String())
	}
	if code := agentsCmd([]string{"live", "a", "c", "--revoke"}, &out, &errw); code != 0 || calls[1] != "DELETE /v1/agents/a/connections/c/live " {
		t.Fatalf("revoke: %d %v", code, calls)
	}
	if code := agentsCmd([]string{"live", "a", "c"}, &out, &errw); code != 2 {
		t.Fatalf("no version: %d", code)
	}
	out.Reset()
	if code := agentsCmd([]string{"list", "--pending"}, &out, &errw); code != 0 || !strings.Contains(out.String(), `"a"`) || strings.Contains(out.String(), `"b"`) {
		t.Fatalf("pending: %d %s", code, out.String())
	}
}
