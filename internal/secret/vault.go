package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// VaultConfig is the vault backend: a KV v2 mount of one Vault.
type VaultConfig struct {
	// Addr is scheme://host[:port] of the active node or a balancer: the core follows no redirect.
	Addr string
	// Mount is the KV v2 mount, Prefix the path vault: references are relative to.
	Mount, Prefix string
	// Token is a token by value: the core renews it at half of its time to live. TokenFile is a file
	// Vault Agent keeps fresh: the core reads it again every minute and after 403 and renews nothing.
	Token, TokenFile string
	// HTTP is the client; its redirects are refused.
	HTTP *http.Client
}

// vault timing.
const (
	vaultTokenFileEvery = time.Minute
	vaultRetryMin       = time.Second
	vaultRetryMax       = time.Minute
)

// errVaultNotReady is a read before the core could check the token and the prefix.
var errVaultNotReady = errors.New("vault is not reachable yet")

// vaultBackend reads vault: references.
type vaultBackend struct {
	cfg  VaultConfig
	mask *Set
	log  *slog.Logger
	now  func() time.Time

	mu       sync.Mutex
	token    string
	ready    bool
	problem  string    // why the backend is not ready: the reason of every read until it is
	retryAt  time.Time // the next check of a backend that is not ready
	backoff  time.Duration
	renewAt  time.Time // zero: nothing to renew
	fileRead time.Time
}

func newVault(cfg VaultConfig, mask *Set, log *slog.Logger, now func() time.Time) *vaultBackend {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: readTimeout}
	}
	c := *cfg.HTTP
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTP = &c
	cfg.Prefix = strings.Trim(cfg.Prefix, "/")
	v := &vaultBackend{cfg: cfg, mask: mask, log: log, now: now, token: cfg.Token, problem: errVaultNotReady.Error()}
	if cfg.Token != "" {
		mask.Add(cfg.Token)
	}
	return v
}

// vaultError is an error of the client without the path, the query and the headers of the request.
func vaultError(op string, err error) error {
	class := "failure"
	var ue interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ue) && ue.Timeout():
		class = "timeout"
	case errors.Is(err, context.Canceled):
		class = "cancelled"
	}
	return fmt.Errorf("vault %s: %s", op, class)
}

// do makes one request to Vault with the token of now. A redirect is an error: the token never goes to
// another host.
func (v *vaultBackend) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, v.cfg.Addr+path, rd)
	if err != nil {
		return 0, nil, vaultError(strings.ToLower(method), err)
	}
	v.mu.Lock()
	tok := v.token
	v.mu.Unlock()
	req.Header.Set("X-Vault-Token", tok)
	resp, err := v.cfg.HTTP.Do(req)
	if err != nil {
		return 0, nil, vaultError(strings.ToLower(method), err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, nil, fmt.Errorf("vault answered a redirect (%d): set CHARTER_VAULT_ADDR to the active node", resp.StatusCode)
	}
	return resp.StatusCode, raw, nil
}

// readTokenFile reads the token Vault Agent keeps in a file.
func (v *vaultBackend) readTokenFile() error {
	if v.cfg.TokenFile == "" {
		return nil
	}
	b, err := os.ReadFile(v.cfg.TokenFile)
	if err != nil {
		return errors.New("CHARTER_VAULT_TOKEN_FILE cannot be read")
	}
	tok := strings.TrimRight(string(b), "\r\n")
	v.mask.Add(tok)
	v.mu.Lock()
	v.token, v.fileRead = tok, v.now()
	v.mu.Unlock()
	return nil
}

// tokenInfo is what lookup-self says of the token.
type tokenInfo struct {
	TTL       int64 `json:"ttl"`
	Renewable bool  `json:"renewable"`
	Period    int64 `json:"period"`
}

// check reads the token and checks that the prefix can be read: a prefix that is wrong or not allowed
// would answer 404 for every key, and agents would go on the fallback key.
func (v *vaultBackend) check(ctx context.Context) error {
	if err := v.readTokenFile(); err != nil {
		return err
	}
	code, raw, err := v.do(ctx, http.MethodGet, "/v1/auth/token/lookup-self", nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("vault token lookup: HTTP %d", code)
	}
	var info struct {
		Data tokenInfo `json:"data"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return errors.New("vault token lookup: an answer the core cannot read")
	}
	path := "/v1/" + v.cfg.Mount + "/metadata/" + v.cfg.Prefix + "?list=true"
	code, _, err = v.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("the prefix %q of the mount %q cannot be read (HTTP %d): check CHARTER_VAULT_MOUNT, CHARTER_VAULT_PREFIX and the policy of the token",
			v.cfg.Prefix, v.cfg.Mount, code)
	}
	v.mu.Lock()
	v.renewAt = time.Time{}
	if v.cfg.TokenFile == "" && info.Data.TTL > 0 {
		if info.Data.Renewable {
			v.renewAt = v.now().Add(time.Duration(info.Data.TTL) * time.Second / 2)
		} else {
			v.log.Error("vault token is not renewable: secrets fail once it expires; use a periodic token or Vault Agent (CHARTER_VAULT_TOKEN_FILE)",
				"expires_in", time.Duration(info.Data.TTL)*time.Second)
		}
	}
	v.mu.Unlock()
	return nil
}

// ensure makes the backend ready: at once when it is, else one check when its pause is over.
func (v *vaultBackend) ensure(ctx context.Context) error {
	v.mu.Lock()
	if v.ready {
		v.mu.Unlock()
		return nil
	}
	if v.now().Before(v.retryAt) {
		p := v.problem
		v.mu.Unlock()
		return errors.New(p)
	}
	v.mu.Unlock()
	err := v.check(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.backoff = min(max(2*v.backoff, vaultRetryMin), vaultRetryMax)
		v.retryAt, v.problem = v.now().Add(v.backoff), v.mask.String(err.Error())
		return errors.New(v.problem)
	}
	if !v.ready {
		v.log.Info("vault backend ready", "mount", v.cfg.Mount, "prefix", v.cfg.Prefix)
	}
	v.ready, v.backoff, v.problem = true, 0, ""
	return nil
}

// Read reads vault:PATH#KEY: 404 or a secret without the version is no value; 403 reads the token
// file again and asks once more; a key that is not there or not a string is an error.
func (v *vaultBackend) Read(ctx context.Context, r Ref) (string, error) {
	if err := v.ensure(ctx); err != nil {
		return "", err
	}
	path := "/v1/" + v.cfg.Mount + "/data/" + strings.TrimPrefix(v.cfg.Prefix+"/"+r.Path, "/")
	code, raw, err := v.do(ctx, http.MethodGet, path, nil)
	if err == nil && code == http.StatusForbidden && v.cfg.TokenFile != "" {
		if ferr := v.readTokenFile(); ferr == nil {
			code, raw, err = v.do(ctx, http.MethodGet, path, nil)
		}
	}
	switch {
	case err != nil:
		return "", err
	case code == http.StatusNotFound:
		return "", ErrNoValue
	case code == http.StatusForbidden:
		return "", fmt.Errorf("vault refused the token for %s (403)", r)
	case code != http.StatusOK:
		return "", fmt.Errorf("vault answered HTTP %d for %s", code, r)
	}
	var doc struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("vault: an answer the core cannot read for %s", r)
	}
	if doc.Data.Data == nil {
		return "", ErrNoValue // the latest version is deleted
	}
	val, ok := doc.Data.Data[r.Key]
	if !ok {
		return "", fmt.Errorf("vault secret %s has no key %q", r.Path, r.Key)
	}
	s, ok := val.(string)
	if !ok {
		return "", fmt.Errorf("the key %q of vault secret %s is not a string", r.Key, r.Path)
	}
	return s, nil
}

// tick does what is due: the check of a backend that is not ready, the token file every minute, the
// renewal of the token at half of its time to live.
func (v *vaultBackend) tick(ctx context.Context) {
	v.mu.Lock()
	ready, renewAt, fileRead := v.ready, v.renewAt, v.fileRead
	v.mu.Unlock()
	now := v.now()
	switch {
	case !ready:
		_ = v.ensure(ctx)
	case v.cfg.TokenFile != "" && now.Sub(fileRead) >= vaultTokenFileEvery:
		if err := v.readTokenFile(); err != nil {
			v.log.Warn("vault token file not read", "err", err)
		}
	case !renewAt.IsZero() && !now.Before(renewAt):
		v.renew(ctx)
	}
}

// renew asks Vault to extend the token; the next renewal is at half of the new time to live.
func (v *vaultBackend) renew(ctx context.Context) {
	code, raw, err := v.do(ctx, http.MethodPost, "/v1/auth/token/renew-self", map[string]any{})
	var out struct {
		Auth struct {
			LeaseDuration int64 `json:"lease_duration"`
			Renewable     bool  `json:"renewable"`
		} `json:"auth"`
	}
	if err == nil && code == http.StatusOK {
		err = json.Unmarshal(raw, &out)
	} else if err == nil {
		err = fmt.Errorf("HTTP %d", code)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case err != nil:
		v.log.Warn("vault token not renewed, trying again", "err", v.mask.String(err.Error()))
		v.renewAt = v.now().Add(vaultRetryMax)
	case out.Auth.LeaseDuration <= 0:
		v.renewAt = time.Time{}
	default:
		v.renewAt = v.now().Add(time.Duration(out.Auth.LeaseDuration) * time.Second / 2)
		if !out.Auth.Renewable {
			v.log.Error("vault token reached its max TTL and is not renewable any more: use a periodic token or Vault Agent")
			v.renewAt = time.Time{}
		}
	}
}

// run keeps the backend: checks, the token file and renewals, every second, until ctx ends.
func (v *vaultBackend) run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		v.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
