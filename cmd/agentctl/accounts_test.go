package main

import (
	"bytes"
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
	calls = nil
	if code, _, errw := run("platform", "bob"); code != 0 || calls[1] != "PUT /v1/accounts/22222222-2222-2222-2222-222222222222/platform" {
		t.Fatalf("grant by name: %d %s %v", code, errw, calls)
	}
	calls = nil
	if code, _, _ := run("platform", "22222222-2222-2222-2222-222222222222", "--revoke"); code != 0 ||
		len(calls) != 1 || calls[0] != "DELETE /v1/accounts/22222222-2222-2222-2222-222222222222/platform" {
		t.Fatalf("revoke by id: %d %v", code, calls)
	}
	calls = nil
	if code, _, errw := run("platform", "alice"); code != 1 || !strings.Contains(errw, "give the id") || len(calls) != 1 {
		t.Fatalf("an ambiguous name: %d %s %v", code, errw, calls)
	}
	if code, _, errw := run("platform", "nobody"); code != 1 || !strings.Contains(errw, "no account named") {
		t.Fatalf("an unknown name: %d %s", code, errw)
	}
	calls = nil
	var out2, errw2 bytes.Buffer
	if code := agentsCmd([]string{"transfer", "b-demo", "bob"}, &out2, &errw2); code != 0 ||
		calls[1] != "POST /v1/agents/b-demo/transfer" || !strings.Contains(out2.String(), "22222222") {
		t.Fatalf("transfer: %d %s %v", code, errw2.String(), calls)
	}
}
