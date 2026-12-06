package secret_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/secret"
)

func TestParseRef(t *testing.T) {
	for _, ok := range []string{"env:CHARTER_SECRET_JIRA", "env:CHARTER_SECRET_MCP_AGENT_{agent}", "file:jira", "file:mcp/agents/{agent}",
		"file:..data/jira", "db:jira-token", "vault:mcp/jira#token", "vault:mcp/agents/{agent}#token"} {
		r, err := secret.ParseRef(ok)
		if err != nil {
			t.Errorf("%q: %v", ok, err)
			continue
		}
		if r.Canonical() != ok {
			t.Errorf("%q: canonical %q", ok, r.Canonical())
		}
	}
	// story 3.8b: synonyms and escapes are refused by the grammar, so a canonical form is unique
	for _, bad := range []string{"file:./jira", "file:a//jira", "file:../x", "file:/etc/x", "file:jira/", "vault:mcp//jira#token",
		"vault:mcp/jira", "env:CHARTER_DATABASE_URL", "env:charter_secret_x", "db:Jira", "x:y", "env:", "jira"} {
		if _, err := secret.ParseRef(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	tpl, _ := secret.ParseRef("env:CHARTER_SECRET_MCP_AGENT_{agent}")
	if got := tpl.Expand("alert-triage").Canonical(); got != "env:CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE" {
		t.Fatalf("expand %q", got)
	}
	// agents named default or fallback never land on the fallback key
	if got := tpl.Expand("fallback").Canonical(); got == "env:CHARTER_SECRET_MCP__FALLBACK" {
		t.Fatalf("an agent took the fallback key: %q", got)
	}
	if !tpl.Pattern().MatchString("env:CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE") || tpl.Pattern().MatchString("env:CHARTER_SECRET_MCP__FALLBACK") {
		t.Fatal("pattern of the template")
	}
	vt, _ := secret.ParseRef("vault:mcp/{agent}#token")
	if vt.OwnPrefix() || !tpl.OwnPrefix() {
		t.Fatal("own prefix of a template")
	}
	if p, _ := secret.ParseRef("db:x"); p.Supported() == nil || !strings.Contains(p.Supported().Error(), "is not supported by this core version") {
		t.Fatalf("db: %v", p.Supported())
	}
	if p, _ := secret.ParseRef("vault:a#b"); p.Supported() != nil {
		t.Fatalf("vault: %v", p.Supported())
	}
}

func ref(t *testing.T, s string) secret.Ref {
	t.Helper()
	r, err := secret.ParseRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Stories 3.10 and 3.11: file: stays inside the directory, a symlink out is refused, a symlink in
// (Kubernetes ..data) is followed; CHARTER_SECRET_X_FILE is read; "no value" differs from a failure.
func TestStoreEnvFile(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	write := func(p, v string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "..2026_12_05", "jira"), "jira-token-0123456789\n")
	if err := os.Symlink("..2026_12_05", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "jira"), filepath.Join(dir, "jira")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(outside, "x"), "outside-0123456789")
	if err := os.Symlink(filepath.Join(outside, "x"), filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "short"), "short")
	mk := secret.NewSet(nil)
	s, err := secret.NewStore(secret.StoreConfig{Dir: dir, Masker: mk})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if v, err := s.Value(ctx, ref(t, "file:jira")); err != nil || v != "jira-token-0123456789" {
		t.Fatalf("file through ..data: %q %v", v, err)
	}
	if mk.String("jira-token-0123456789") != "[masked]" {
		t.Fatal("a value read is masked")
	}
	if _, err := s.Value(ctx, ref(t, "file:out")); err == nil || errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("a symlink out of the directory must be a failure: %v", err)
	}
	if _, err := s.Value(ctx, ref(t, "file:none")); !errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("a missing file is no value: %v", err)
	}
	if _, err := s.Value(ctx, ref(t, "file:short")); err == nil {
		t.Fatal("a value shorter than 8 characters is used")
	}

	f := filepath.Join(outside, "env")
	write(f, "env-file-key-0123\n")
	t.Setenv("CHARTER_SECRET_JIRA_FILE", f)
	if v, err := s.Value(ctx, ref(t, "env:CHARTER_SECRET_JIRA")); err != nil || v != "env-file-key-0123" {
		t.Fatalf("_FILE: %q %v", v, err)
	}
	t.Setenv("CHARTER_SECRET_BROKEN_FILE", filepath.Join(outside, "missing"))
	if _, err := s.Value(ctx, ref(t, "env:CHARTER_SECRET_BROKEN")); err == nil || errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("an unreadable _FILE is a failure, not no value: %v", err)
	}
	if _, err := s.Value(ctx, ref(t, "env:CHARTER_SECRET_NONE")); !errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("an unset variable is no value: %v", err)
	}

	// rotation: the file changes behind the same reference, the refresh reads it, the old value stays masked
	write(filepath.Join(dir, "..2026_12_06", "jira"), "jira-token-rotated-01")
	_ = os.Remove(filepath.Join(dir, "..data"))
	if err := os.Symlink("..2026_12_06", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	s.Refresh(ctx, nil)
	if v, _ := s.Value(ctx, ref(t, "file:jira")); v != "jira-token-rotated-01" {
		t.Fatalf("after rotation %q", v)
	}
	if mk.String("jira-token-0123456789") != "[masked]" {
		t.Fatal("a rotated value stays masked")
	}
	// rotated to a value too short to mask: status error, the value is not given out
	write(filepath.Join(dir, "..2026_12_07", "jira"), "short")
	_ = os.Remove(filepath.Join(dir, "..data"))
	if err := os.Symlink("..2026_12_07", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	s.Refresh(ctx, nil)
	if v, err := s.Value(ctx, ref(t, "file:jira")); err == nil || v == "short" {
		t.Fatalf("a short value after rotation is used: %q %v", v, err)
	}
	if st, _ := s.Status(ref(t, "file:jira")); st != secret.StatusError {
		t.Fatalf("a short value after rotation: status %s", st)
	}
	// back to a good value for the checks below
	_ = os.Remove(filepath.Join(dir, "..data"))
	if err := os.Symlink("..2026_12_06", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	s.Refresh(ctx, nil)
	// a failure on refresh keeps the last value; no value drops it
	write(f, "")
	_ = os.Remove(f)
	t.Setenv("CHARTER_SECRET_JIRA_FILE", "")
	s.Refresh(ctx, nil)
	if _, err := s.Value(ctx, ref(t, "env:CHARTER_SECRET_JIRA")); !errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("a value gone is dropped: %v", err)
	}
	if st, _ := s.Status(ref(t, "file:jira")); st != secret.StatusOK {
		t.Fatalf("status %s", st)
	}
}

func TestStoreFileOff(t *testing.T) {
	s, err := secret.NewStore(secret.StoreConfig{Now: func() time.Time { return time.Unix(0, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	if s.On(secret.BackendFile) || !s.On(secret.BackendEnv) {
		t.Fatal("backends on")
	}
	if _, err := s.Value(context.Background(), ref(t, "file:jira")); err == nil || !strings.Contains(err.Error(), "backend file is off") {
		t.Fatalf("file without a directory: %v", err)
	}
}

// The key of an agent by template: own key, else the fallback when there is no own value; a failure to
// read the own key never falls back.
func TestAgentKey(t *testing.T) {
	s, _ := secret.NewStore(secret.StoreConfig{})
	own, fb := ref(t, "env:CHARTER_SECRET_MCP_AGENT_{agent}"), ref(t, "env:CHARTER_SECRET_MCP__FALLBACK")
	ctx := context.Background()
	t.Setenv("CHARTER_SECRET_MCP_AGENT_ALERT_TRIAGE", "own-key-0123456789")
	t.Setenv("CHARTER_SECRET_MCP__FALLBACK", "fallback-key-01234")
	if v, via, err := s.AgentKey(ctx, own, &fb, "alert-triage"); err != nil || via || v != "own-key-0123456789" {
		t.Fatalf("own %q %v %v", v, via, err)
	}
	if v, via, err := s.AgentKey(ctx, own, &fb, "report-bot"); err != nil || !via || v != "fallback-key-01234" {
		t.Fatalf("fallback %q %v %v", v, via, err)
	}
	if _, _, err := s.AgentKey(ctx, own, nil, "report-bot"); !errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("no own key, no fallback: %v", err)
	}
	t.Setenv("CHARTER_SECRET_MCP_AGENT_BROKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, via, err := s.AgentKey(ctx, own, &fb, "broken"); err == nil || via || errors.Is(err, secret.ErrNoValue) {
		t.Fatalf("an unreadable own key is a failure, not the fallback: %v %v", via, err)
	}
}
