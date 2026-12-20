package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
	for _, v := range []string{"CHARTER_API_TOKENS", "CHARTER_RUNNER_TOKENS"} {
		tokens, err := tokensFrom(v)
		if err != nil {
			return nil, err
		}
		for tok := range tokens {
			out = append(out, tok)
		}
	}
	bots, err := MMBots()
	if err != nil {
		return nil, err
	}
	for _, tok := range bots {
		out = append(out, tok)
	}
	for _, name := range []string{"CHARTER_DATABASE_URL", "CHARTER_MIGRATE_DATABASE_URL", "CHARTER_CH_URL"} {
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

var (
	vaultMount  = regexp.MustCompile(`^[a-z0-9_-]+$`)
	vaultPrefix = regexp.MustCompile(`^[a-z0-9_/-]*$`)
)

// Vault reads the settings of the vault backend; nil when CHARTER_VAULT_ADDR is not set. A wrong value
// stops the start with the name of the setting.
func Vault() (*secret.VaultConfig, error) {
	addr := Env("CHARTER_VAULT_ADDR")
	if addr == "" {
		return nil, nil
	}
	u, err := url.Parse(addr)
	switch {
	case err != nil:
		return nil, fmt.Errorf("CHARTER_VAULT_ADDR: %w", err)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/"):
		return nil, errors.New("CHARTER_VAULT_ADDR is scheme://host[:port], without a user, a path or a query")
	case u.Scheme == "https" && u.Host != "":
	case u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"):
	default:
		return nil, errors.New("CHARTER_VAULT_ADDR is https://, http:// only for localhost and 127.0.0.1")
	}
	cfg := &secret.VaultConfig{Addr: u.Scheme + "://" + u.Host, Mount: "secret", Prefix: "charter"}
	tok := os.Getenv("CHARTER_VAULT_TOKEN")
	file := os.Getenv("CHARTER_VAULT_TOKEN_FILE")
	switch {
	case tok != "":
		cfg.Token = tok // a value: the core renews it
	case file != "":
		if _, err := os.ReadFile(file); err != nil {
			return nil, fmt.Errorf("CHARTER_VAULT_TOKEN_FILE cannot be read: %w", errors.Unwrap(err))
		}
		cfg.TokenFile = file // Vault Agent renews it: the core reads it again every minute and after 403
	default:
		return nil, errors.New("CHARTER_VAULT_TOKEN is empty while CHARTER_VAULT_ADDR is set")
	}
	if m, ok := os.LookupEnv("CHARTER_VAULT_MOUNT"); ok {
		if !vaultMount.MatchString(m) {
			return nil, errors.New("CHARTER_VAULT_MOUNT is [a-z0-9_-]+")
		}
		cfg.Mount = m
	}
	if p, ok := os.LookupEnv("CHARTER_VAULT_PREFIX"); ok {
		if !vaultPrefix.MatchString(p) || strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, "//") {
			return nil, errors.New("CHARTER_VAULT_PREFIX is a path [a-z0-9_/-]* without a leading /, .. or //")
		}
		cfg.Prefix = strings.TrimSuffix(p, "/")
	}
	return cfg, nil
}

// SecretsKeys reads the master keys of the db backend: CHARTER_SECRETS_KEY and, while values are
// re-encrypted, CHARTER_SECRETS_KEY_OLD, each base64 of 32 bytes. No key turns the backend off.
func SecretsKeys() (key, old []byte, err error) {
	read := func(name string) ([]byte, error) {
		v, _, err := SecretEnv(name)
		if err != nil || v == "" {
			return nil, err
		}
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("%s is base64 of 32 bytes (openssl rand -base64 32)", name)
		}
		return b, nil
	}
	if key, err = read("CHARTER_SECRETS_KEY"); err != nil {
		return nil, nil, err
	}
	if old, err = read("CHARTER_SECRETS_KEY_OLD"); err != nil {
		return nil, nil, err
	}
	switch {
	case old != nil && key == nil:
		return nil, nil, errors.New("CHARTER_SECRETS_KEY_OLD is set without CHARTER_SECRETS_KEY")
	case old != nil && bytes.Equal(key, old):
		return nil, nil, errors.New("CHARTER_SECRETS_KEY_OLD equals CHARTER_SECRETS_KEY: set the new key in CHARTER_SECRETS_KEY")
	}
	return key, old, nil
}
