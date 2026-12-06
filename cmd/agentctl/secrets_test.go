package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecretsCmd(t *testing.T) {
	type req struct{ method, path, body string }
	var got []req
	status, answer := http.StatusNoContent, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, req{r.Method, r.URL.Path, string(b)})
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	t.Setenv("CHARTER_URL", srv.URL)
	t.Setenv("CHARTER_TOKEN", "t")
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errw bytes.Buffer
		code := secretsCmd(args, strings.NewReader(stdin), &out, &errw)
		return code, out.String(), errw.String()
	}
	// the value comes from stdin without its trailing newline; arguments never carry it
	if code, out, _ := run("jira-token-0123456789\n", "set", "jira-token"); code != 0 || out != "stored db:jira-token\n" ||
		got[0] != (req{"PUT", "/v1/secrets/jira-token/value", `{"value":"jira-token-0123456789"}`}) {
		t.Fatalf("set: %d %q %+v", code, out, got)
	}
	if code, _, errw := run("short\n", "set", "jira-token"); code != 2 || !strings.Contains(errw, "shorter than 8") || len(got) != 1 {
		t.Fatalf("short: %d %q, requests %d", code, errw, len(got))
	}
	if code, _, _ := run("", "set", "jira-token", "the-value-0123456789"); code != 2 || len(got) != 1 {
		t.Fatalf("a value in the arguments: %d", code)
	}
	if code, out, _ := run("", "delete", "jira-token"); code != 0 || out != "deleted db:jira-token\n" || got[1].method != "DELETE" {
		t.Fatalf("delete: %d %q", code, out)
	}
	status, answer = http.StatusNotFound, `{"error":"no value of db:x","code":"not_found"}`
	if code, _, errw := run("", "delete", "x"); code != 1 || !strings.Contains(errw, "not_found") {
		t.Fatalf("delete without a value: %d %q", code, errw)
	}
	status, answer = http.StatusOK, `{"rekeyed":12,"remaining_old":0}`
	if code, out, _ := run("", "rekey"); code != 0 || out != "re-encrypted 12, left under the old key 0\n" || got[3].path != "/v1/secrets/rekey" {
		t.Fatalf("rekey: %d %q", code, out)
	}
	status, answer = http.StatusConflict, `{"error":"values are encrypted with another key","code":"no_old_key"}`
	if code, _, errw := run("", "rekey"); code != 1 || !strings.Contains(errw, "no_old_key") {
		t.Fatalf("rekey without the old key: %d %q", code, errw)
	}
}
