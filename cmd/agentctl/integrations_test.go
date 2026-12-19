package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrationsApply(t *testing.T) {
	var got struct {
		query, ctype, body string
	}
	answer := `{"applied":false,"unchanged":false,"base_revision":"sha256:91ab","revision":"sha256:4f1c","source":"prod",
	  "diff":{"mcp_servers":{"added":["grafana"],"changed":["jira"],"removed":[]},
	          "secrets":{"added":[],"changed":[],"removed":[],"bound":[{"ref":"env:CHARTER_SECRET_GRAFANA","origin":"https://grafana-mcp.example.com:443"}],"rebound":[]},
	          "access":{"added":[{"agent":"ticket-triage","server":"jira","ref":"jira","function":"create_issue","via":"action","approval":"required"}],"removed":[],"invalidated":[]},
	          "read_descriptions_changed":["jira.search"]},
	  "secrets":[{"name":"grafana-token","ref":"env:CHARTER_SECRET_GRAFANA","backend":"env","status":"unchecked","reason":"new binding, applied by the platform team","fallback_agents":[]}],
	  "servers":[{"name":"jira","status":"ok","functions":14,"mutating":["jira.create_issue","jira.delete_issue"]}],
	  "agents":[{"agent":"ticket-triage","declared":["jira.create_issue","jira.delete_issue","jira.get_issue"],"visible":{"loop":["jira.get_issue"],"action":["jira.create_issue","jira.get_issue"]},
	             "missing":["jira.delete_issue"],"mutating_declared":[],"acts_without_approval":[{"scenario":"transition:done","function":"jira.create_issue","denied_by_approval_required":true}]}],
	  "loop_access":[],"unreferenced_bindings":[],"two_refs":[],"warnings":["server jira: auth header with agents \"*\""]}`
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.query, got.ctype, got.body = r.URL.RawQuery, r.Header.Get("Content-Type"), string(b)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	t.Setenv("CHARTER_URL", srv.URL)
	t.Setenv("CHARTER_TOKEN", "t")
	f := filepath.Join(t.TempDir(), "integrations.yaml")
	_ = os.WriteFile(f, []byte("kind: Integrations\n"), 0o600)
	var out, errw bytes.Buffer
	if code := integrationsCmd([]string{"apply", f, "--dry-run", "--revision", "none", "--expect", "sha256:4f1c"}, &out, &errw); code != 0 {
		t.Fatalf("code %d %s", code, errw.String())
	}
	if got.ctype != "application/yaml" || got.body != "kind: Integrations\n" || !strings.Contains(got.query, "dry_run=true") ||
		!strings.Contains(got.query, "revision=none") || !strings.Contains(got.query, "expect=sha256%3A4f1c") {
		t.Fatalf("request %+v", got)
	}
	for _, want := range []string{"source prod, base sha256:91ab -> sha256:4f1c (dry run, nothing applied)", "+ grafana", "~ jira",
		"new binding env:CHARTER_SECRET_GRAFANA -> https://grafana-mcp.example.com:443", "+ ticket-triage jira.create_issue (via action, approval required)",
		"descriptions changed: jira.search", "grafana-token", "unchecked", "jira: jira.create_issue, jira.delete_issue", "missing: jira.delete_issue",
		"acts without approval: transition:done jira.create_issue (denied: approval required)", "warnings"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, out.String())
		}
	}
	answer = `{"applied":false,"unchanged":true,"revision":"sha256:4f1c","base_revision":"sha256:4f1c","source":"prod","diff":{}}`
	out.Reset()
	if code := integrationsCmd([]string{"apply", f}, &out, &errw); code != 0 || !strings.Contains(out.String(), "unchanged: the file is already applied, revision sha256:4f1c") {
		t.Fatalf("unchanged %d %s", code, out.String())
	}
	status = http.StatusUnprocessableEntity
	answer = `{"error":"the integrations file has problems","code":"invalid","problems":[{"path":"secrets[0].ref","msg":"bad"},{"path":"access[1].via","msg":"action or loop"}]}`
	errw.Reset()
	if code := integrationsCmd([]string{"apply", f}, &out, &errw); code != 1 || !strings.Contains(errw.String(), "secrets[0].ref: bad") ||
		!strings.Contains(errw.String(), "access[1].via: action or loop") {
		t.Fatalf("refusal %d %s", code, errw.String())
	}
	out.Reset()
	if code := integrationsCmd([]string{"apply", f, "--json"}, &out, &errw); code != 1 || !json.Valid(out.Bytes()) {
		t.Fatalf("json %d %s", code, out.String())
	}
	if code := integrationsCmd([]string{"apply"}, &out, &errw); code != 2 {
		t.Fatalf("usage %d", code)
	}
}
