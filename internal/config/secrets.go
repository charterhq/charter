package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/secret"
)

// SecretPrefix starts the names of the settings env: references read.
const SecretPrefix = "CHARTER_SECRET_"

// SecretEnv reads a setting that holds a secret, strictly: a NAME_FILE that cannot be read is an error,
// not "not set" as with Env. set says the setting or its file is given.
func SecretEnv(name string) (value string, set bool, err error) { return secret.LookupEnv(name) }

// SecretNames are the names of the CHARTER_SECRET_* settings of the process, a NAME_FILE named as NAME.
func SecretNames() []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, SecretPrefix) {
			continue
		}
		name = strings.TrimSuffix(name, "_FILE")
		if name != SecretPrefix && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// SecretsDir reads CHARTER_SECRETS_DIR: the root of file: references, an absolute path to a directory.
// Empty means the file backend is off.
func SecretsDir() (string, error) {
	dir, _, err := SecretEnv("CHARTER_SECRETS_DIR")
	if err != nil || dir == "" {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("CHARTER_SECRETS_DIR must be an absolute path, got %q", dir)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("CHARTER_SECRETS_DIR %q is not a directory", dir)
	}
	return dir, nil
}

// Secrets are the values of the settings the core masks from the start, before it reads the registry
// of integrations: keys, tokens, passwords and every CHARTER_SECRET_* (an agent's key may be used on
// another replica first). A user name is not a secret: short common names would mask ordinary words.
func Secrets() ([]string, error) {
	var out []string
	for _, name := range []string{"CHARTER_SECRETS_KEY", "CHARTER_SECRETS_KEY_OLD", "CHARTER_VAULT_TOKEN"} {
		v, _, err := SecretEnv(name)
		if err != nil {
			return nil, err
		}
		if v != "" {
			out = append(out, v)
		}
	}
	for _, name := range SecretNames() {
		// a file that cannot be read now is a failure of that secret when it is used, not of the start
		if v, _, err := SecretEnv(name); err == nil && v != "" {
			out = append(out, v)
		}
	}
	for _, name := range []string{"CHARTER_MODEL_KEY", "CHARTER_BIFROST_KEY", "CHARTER_MM_TOKEN",
		"CHARTER_APPROVAL_SECRET", "CHARTER_OIDC_CLIENT_SECRET", "CHARTER_CH_PASSWORD"} {
		if v := Env(name); v != "" {
			out = append(out, v)
		}
	}
	tokens, err := Tokens()
	if err != nil {
		return nil, err
	}
	for tok := range tokens {
		out = append(out, tok)
	}
	bots, err := MMBots()
	if err != nil {
		return nil, err
	}
	for _, tok := range bots {
		out = append(out, tok)
	}
	for _, name := range []string{"CHARTER_DATABASE_URL", "CHARTER_CH_URL"} {
		v := Env(name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if u.User == nil {
			continue
		}
		if p, ok := u.User.Password(); ok && p != "" {
			out = append(out, p) // decoded
			if raw := rawPassword(v); raw != "" && raw != p {
				out = append(out, raw) // as written in the URL
			}
		}
	}
	return out, nil
}

// rawPassword is the password of a URL as written, before percent-decoding.
func rawPassword(v string) string {
	_, rest, ok := strings.Cut(v, "://")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	i := strings.LastIndex(rest, "@")
	if i < 0 {
		return ""
	}
	_, pass, _ := strings.Cut(rest[:i], ":")
	return pass
}
