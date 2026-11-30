package config_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/charterhq/charter/internal/config"
)

// clean unsets every setting the set reads: a variable of the shell must not leak into the test.
func clean(t *testing.T) {
	for _, n := range []string{"CHARTER_MODEL_KEY", "CHARTER_BIFROST_KEY", "CHARTER_MCP_KEYS", "CHARTER_API_TOKENS",
		"CHARTER_MM_TOKEN", "CHARTER_MM_BOTS", "CHARTER_APPROVAL_SECRET", "CHARTER_OIDC_CLIENT_SECRET",
		"CHARTER_CH_PASSWORD", "CHARTER_CH_URL", "CHARTER_DATABASE_URL"} {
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
		{"CHARTER_MCP_KEYS", "a:mcp-key-0001,*:mcp-key-0002", []string{"mcp-key-0001", "mcp-key-0002"}},
		{"CHARTER_API_TOKENS", "ops:api-token-0000000001", []string{"api-token-0000000001"}},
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
	t.Setenv("CHARTER_MCP_KEYS", "no-separator")
	if _, err := config.Secrets(); err == nil {
		t.Fatal("a broken CHARTER_MCP_KEYS passed")
	}
}
