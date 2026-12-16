package config_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/config"
)

// clean unsets every setting the set reads: a variable of the shell must not leak into the test.
func clean(t *testing.T) {
	for _, n := range []string{"CHARTER_MODEL_KEY", "CHARTER_BIFROST_KEY", "CHARTER_API_TOKENS", "CHARTER_SECRETS_KEY", "CHARTER_SECRETS_KEY_OLD", "CHARTER_VAULT_TOKEN",
		"CHARTER_MM_TOKEN", "CHARTER_MM_BOTS", "CHARTER_APPROVAL_SECRET", "CHARTER_OIDC_CLIENT_SECRET",
		"CHARTER_CH_PASSWORD", "CHARTER_CH_URL", "CHARTER_DATABASE_URL", "CHARTER_RUNNER_TOKENS"} {
		t.Setenv(n, "")
		t.Setenv(n+"_FILE", "")
	}
	for _, n := range config.SecretNames() {
		t.Setenv(n, "")
		t.Setenv(n+"_FILE", "")
	}
}

func TestSecrets(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        []string
	}{
		{"CHARTER_MODEL_KEY", "model-key-0001", []string{"model-key-0001"}},
		{"CHARTER_BIFROST_KEY", "bifrost-key-0001", []string{"bifrost-key-0001"}},
		{"CHARTER_SECRET_MCP_AGENT_A", "mcp-key-0001", []string{"mcp-key-0001"}},
		{"CHARTER_SECRET_MCP__FALLBACK", "mcp-key-0002", []string{"mcp-key-0002"}},
		{"CHARTER_SECRETS_KEY", "c2VjcmV0cy1rZXktMDAwMQ==", []string{"c2VjcmV0cy1rZXktMDAwMQ=="}},
		{"CHARTER_SECRETS_KEY_OLD", "b2xkLWtleS0wMDAx", []string{"b2xkLWtleS0wMDAx"}},
		{"CHARTER_VAULT_TOKEN", "hvs.vault-token-0001", []string{"hvs.vault-token-0001"}},
		{"CHARTER_API_TOKENS", "ops:api-token-0000000001", []string{"api-token-0000000001"}},
		{"CHARTER_RUNNER_TOKENS", "qa:runner-token-000000001", []string{"runner-token-000000001"}},
		{"CHARTER_MM_TOKEN", "mm-token-0001", []string{"mm-token-0001"}},
		{"CHARTER_MM_BOTS", "bot-a:bot-token-0001\nbot-b:bot-token-0002", []string{"bot-token-0001", "bot-token-0002"}},
		{"CHARTER_APPROVAL_SECRET", "approval-0001", []string{"approval-0001"}},
		{"CHARTER_OIDC_CLIENT_SECRET", "oidc-secret-0001", []string{"oidc-secret-0001"}},
		{"CHARTER_CH_PASSWORD", "ch-password-0001", []string{"ch-password-0001"}},
		{"CHARTER_CH_URL", "http://reader:ch-url-pass-0001@ch:8123/db", []string{"ch-url-pass-0001"}},
		{"CHARTER_DATABASE_URL", "postgres://charter:pg%2Fpass%40word@db:5432/charter", []string{"pg/pass@word", "pg%2Fpass%40word"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean(t)
			t.Setenv(tc.name, tc.value)
			got, err := config.Secrets()
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !slices.Contains(got, w) {
					t.Fatalf("%q not in %q", w, got)
				}
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSecretsFromFile(t *testing.T) {
	clean(t)
	f := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(f, []byte("file-key-0001\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHARTER_MODEL_KEY_FILE", f)
	got, err := config.Secrets()
	if err != nil || !slices.Equal(got, []string{"file-key-0001"}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Without gateway keys the set builds; a user name is not a secret.
func TestSecretsWithoutKeys(t *testing.T) {
	clean(t)
	t.Setenv("CHARTER_CH_USER", "reader-name-0001")
	t.Setenv("CHARTER_CH_URL", "http://reader-url-0001@ch:8123")
	got, err := config.Secrets()
	if err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSecretsBadEntry(t *testing.T) {
	clean(t)
	t.Setenv("CHARTER_MM_BOTS", "no-separator")
	if _, err := config.Secrets(); err == nil {
		t.Fatal("a broken CHARTER_MM_BOTS passed")
	}
}

// A CHARTER_SECRET_* from a file is masked from the start; a file that cannot be read is an error of the
// strict reader, not "not set", and stops the start for a key of the core.
func TestSecretEnvStrict(t *testing.T) {
	clean(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "jira")
	if err := os.WriteFile(f, []byte("jira-file-key-0001\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHARTER_SECRET_JIRA_FILE", f)
	t.Setenv("CHARTER_SECRET_BROKEN_FILE", filepath.Join(dir, "missing"))
	got, err := config.Secrets()
	if err != nil || !slices.Equal(got, []string{"jira-file-key-0001"}) {
		t.Fatalf("got %q, %v", got, err)
	}
	if v, set, err := config.SecretEnv("CHARTER_SECRET_BROKEN"); err == nil || !set || v != "" {
		t.Fatalf("an unreadable file must be an error: %q %v %v", v, set, err)
	}
	if _, set, err := config.SecretEnv("CHARTER_SECRET_NONE"); err != nil || set {
		t.Fatalf("not set: %v %v", set, err)
	}
	t.Setenv("CHARTER_SECRETS_KEY_FILE", filepath.Join(dir, "missing"))
	if _, err := config.Secrets(); err == nil {
		t.Fatal("an unreadable CHARTER_SECRETS_KEY_FILE must stop the start")
	}
}

func TestSecretsDir(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		v  string
		ok bool
	}{{"", true}, {dir, true}, {"relative/path", false}, {filepath.Join(dir, "nope"), false}} {
		t.Setenv("CHARTER_SECRETS_DIR", c.v)
		got, err := config.SecretsDir()
		if (err == nil) != c.ok || c.ok && got != c.v {
			t.Errorf("%q: %q %v", c.v, got, err)
		}
	}
}

// The settings of Vault: a wrong one stops the start with its name; without the address the backend is off.
func TestVaultSettings(t *testing.T) {
	for _, k := range []string{"CHARTER_VAULT_ADDR", "CHARTER_VAULT_TOKEN", "CHARTER_VAULT_TOKEN_FILE", "CHARTER_VAULT_MOUNT", "CHARTER_VAULT_PREFIX"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	if cfg, err := config.Vault(); cfg != nil || err != nil {
		t.Fatalf("off: %v %v", cfg, err)
	}
	t.Setenv("CHARTER_VAULT_ADDR", "https://vault.example.com:8200")
	if _, err := config.Vault(); err == nil || !strings.Contains(err.Error(), "CHARTER_VAULT_TOKEN") {
		t.Fatalf("no token: %v", err)
	}
	t.Setenv("CHARTER_VAULT_TOKEN", "root-token-0123456789")
	cfg, err := config.Vault()
	if err != nil || cfg.Addr != "https://vault.example.com:8200" || cfg.Mount != "secret" || cfg.Prefix != "charter" || cfg.Token != "root-token-0123456789" {
		t.Fatalf("defaults %+v %v", cfg, err)
	}
	for addr, ok := range map[string]bool{
		"http://127.0.0.1:8200": true, "http://localhost:8200": true, "http://vault.example.com": false,
		"https://u:p@vault.example.com": false, "https://vault.example.com/v1": false, "https://vault.example.com?x=1": false,
	} {
		t.Setenv("CHARTER_VAULT_ADDR", addr)
		if _, err := config.Vault(); (err == nil) != ok {
			t.Fatalf("%s: %v", addr, err)
		}
	}
	t.Setenv("CHARTER_VAULT_ADDR", "https://vault.example.com")
	for name, vals := range map[string]map[string]bool{
		"CHARTER_VAULT_MOUNT":  {"kv-2": true, "KV": false, "a/b": false},
		"CHARTER_VAULT_PREFIX": {"": true, "teams/charter": true, "/abs": false, "a/../b": false, "A": false},
	} {
		for v, ok := range vals {
			t.Setenv(name, v)
			if _, err := config.Vault(); (err == nil) != ok || err != nil && !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%q: %v", name, v, err)
			}
		}
		_ = os.Unsetenv(name)
	}
	t.Setenv("CHARTER_VAULT_TOKEN", "")
	t.Setenv("CHARTER_VAULT_TOKEN_FILE", "/nonexistent/token")
	if _, err := config.Vault(); err == nil || !strings.Contains(err.Error(), "CHARTER_VAULT_TOKEN_FILE") {
		t.Fatalf("token file: %v", err)
	}
}

// The master keys of the db backend: base64 of 32 bytes, the old one only with a new one and not equal
// to it; no key turns the backend off.
func TestSecretsKeys(t *testing.T) {
	k1 := "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	k2 := "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="
	for _, n := range []string{"CHARTER_SECRETS_KEY", "CHARTER_SECRETS_KEY_OLD"} {
		t.Setenv(n, "")
		t.Setenv(n+"_FILE", "")
	}
	if k, o, err := config.SecretsKeys(); k != nil || o != nil || err != nil {
		t.Fatalf("off: %v %v %v", k, o, err)
	}
	for _, c := range []struct{ key, old, want string }{
		{"short", "", "CHARTER_SECRETS_KEY is base64 of 32 bytes"},
		{"", k1, "without CHARTER_SECRETS_KEY"},
		{k1, k1, "equals CHARTER_SECRETS_KEY"},
		{k1, "AAAA", "CHARTER_SECRETS_KEY_OLD is base64 of 32 bytes"},
	} {
		t.Setenv("CHARTER_SECRETS_KEY", c.key)
		t.Setenv("CHARTER_SECRETS_KEY_OLD", c.old)
		if _, _, err := config.SecretsKeys(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%q/%q: %v", c.key, c.old, err)
		}
	}
	t.Setenv("CHARTER_SECRETS_KEY", k2)
	t.Setenv("CHARTER_SECRETS_KEY_OLD", k1)
	if k, o, err := config.SecretsKeys(); err != nil || len(k) != 32 || len(o) != 32 || k[0] != 2 || o[0] != 1 {
		t.Fatalf("keys %v %v %v", k, o, err)
	}
	t.Setenv("CHARTER_SECRETS_KEY", "")
	t.Setenv("CHARTER_SECRETS_KEY_OLD", "")
	t.Setenv("CHARTER_SECRETS_KEY_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, _, err := config.SecretsKeys(); err == nil || !strings.Contains(err.Error(), "CHARTER_SECRETS_KEY_FILE") {
		t.Fatalf("unreadable file: %v", err)
	}
}
