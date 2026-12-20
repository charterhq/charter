package secret

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/tenant"
)

// fakeVault is a KV v2 mount "secret" of a Vault with tokens, policies by path and failure modes.
type fakeVault struct {
	mu      sync.Mutex
	data    map[string]map[string]any // path under the mount -> keys
	tokens  map[string]*fakeToken
	deny    map[string]bool // paths the policy does not allow
	mode    string          // "", "500", "down", "redirect=<url>"
	renews  int
	reqs    int
	tokSeen []string
}

type fakeToken struct {
	ttl       int64
	renewable bool
	expired   bool
}

func newFakeVault(t *testing.T) (*fakeVault, *httptest.Server) {
	f := &fakeVault{data: map[string]map[string]any{}, tokens: map[string]*fakeToken{}, deny: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeVault) set(path string, kv map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[path] = kv
}

func (f *fakeVault) setMode(m string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = m
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs++
	tok := r.Header.Get("X-Vault-Token")
	f.tokSeen = append(f.tokSeen, tok)
	switch {
	case f.mode == "500" || f.mode == "down":
		w.WriteHeader(http.StatusInternalServerError)
		return
	case strings.HasPrefix(f.mode, "redirect="):
		http.Redirect(w, r, strings.TrimPrefix(f.mode, "redirect=")+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	info := f.tokens[tok]
	if info == nil || info.expired {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/v1/auth/token/lookup-self":
		write(map[string]any{"data": map[string]any{"ttl": info.ttl, "renewable": info.renewable}})
	case r.URL.Path == "/v1/auth/token/renew-self":
		f.renews++
		write(map[string]any{"auth": map[string]any{"lease_duration": info.ttl, "renewable": info.renewable}})
	case strings.HasPrefix(r.URL.Path, "/v1/secret/metadata/"):
		prefix := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/secret/metadata/"), "/")
		if f.deny[prefix] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		for p := range f.data {
			if prefix == "" || strings.HasPrefix(p, prefix+"/") {
				write(map[string]any{"data": map[string]any{"keys": []string{"x"}}})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case strings.HasPrefix(r.URL.Path, "/v1/secret/data/"):
		p := strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")
		if f.deny[p] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		kv, ok := f.data[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(map[string]any{"data": map[string]any{"data": kv}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func vaultStore(t *testing.T, cfg VaultConfig) (*Store, *clock, *logBuf, *Set) {
	t.Helper()
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	logs := &logBuf{}
	mask := NewSet(nil)
	if cfg.Mount == "" {
		cfg.Mount = "secret"
	}
	s, err := NewStore(StoreConfig{Vault: &cfg, Masker: mask, Now: c.now, Log: slog.New(slog.NewJSONHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return s, c, logs, mask
}

func mustRef(t *testing.T, s string) Ref {
	t.Helper()
	r, err := ParseRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// SC-004, stories 3.2 and 3.4: a value changed in Vault is read on the refresh; Vault failing keeps the
// last value with the status error; 404 of an agent's own key falls back, 403 never does; a key that is
// not there or not a string is an error.
func TestVaultRead(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["root-token-0123456789"] = &fakeToken{}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789", "n": 5})
	f.set("charter/mcp/agents/fallback", map[string]any{"token": "fallback-key-0123456789"})
	f.deny["charter/mcp/agents/denied-agent"] = true
	s, c, _, mask := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "root-token-0123456789"})
	ctx := tenant.Background()
	jira := mustRef(t, "vault:mcp/jira#token")
	if v, err := s.Value(ctx, jira); err != nil || v != "jira-token-0123456789" {
		t.Fatalf("value %q %v", v, err)
	}
	if mask.String("root-token-0123456789 jira-token-0123456789") != "[masked] [masked]" {
		t.Fatal("the token and the value are masked")
	}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-rotated-99", "n": 5})
	if v, _ := s.Value(ctx, jira); v != "jira-token-0123456789" {
		t.Fatal("the cache answers between refreshes")
	}
	c.add(RefreshPeriod)
	s.Refresh(ctx, nil)
	if v, _ := s.Value(ctx, jira); v != "jira-token-rotated-99" {
		t.Fatalf("after the refresh %q", v)
	}
	// Vault fails: the last value holds, the status says error
	f.setMode("500")
	s.Refresh(ctx, nil)
	if v, err := s.Value(ctx, jira); err != nil || v != "jira-token-rotated-99" {
		t.Fatalf("the last value while Vault fails: %q %v", v, err)
	}
	if st, reason := s.Status(jira); st != StatusError || !strings.Contains(reason, "HTTP 500") {
		t.Fatalf("status %s %q", st, reason)
	}
	f.setMode("")
	// the key of an agent: 404 falls back, 403 does not
	own, fb := mustRef(t, "vault:mcp/agents/{agent}#token"), mustRef(t, "vault:mcp/agents/fallback#token")
	if v, via, err := s.AgentKey(ctx, own, &fb, "no-key-agent"); err != nil || !via || v != "fallback-key-0123456789" {
		t.Fatalf("404 falls back: %q %v %v", v, via, err)
	}
	if _, via, err := s.AgentKey(ctx, own, &fb, "denied-agent"); err == nil || via || !strings.Contains(err.Error(), "403") {
		t.Fatalf("403 never falls back: %v %v", via, err)
	}
	for ref, want := range map[string]string{"vault:mcp/jira#nope": `has no key "nope"`, "vault:mcp/jira#n": "is not a string"} {
		c.add(RereadEvery)
		if _, err := s.Value(ctx, mustRef(t, ref)); err == nil || errors.Is(err, ErrNoValue) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", ref, err)
		}
	}
}

// A redirect is an error and the token does not go to the other host.
func TestVaultRedirect(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["root-token-0123456789"] = &fakeToken{}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789"})
	other, osrv := newFakeVault(t)
	s, _, _, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "root-token-0123456789"})
	ctx := tenant.Background()
	if _, err := s.Value(ctx, mustRef(t, "vault:mcp/jira#token")); err != nil {
		t.Fatal(err)
	}
	f.setMode("redirect=" + osrv.URL)
	s.Refresh(ctx, nil)
	if st, reason := s.Status(mustRef(t, "vault:mcp/jira#token")); st != StatusError || !strings.Contains(reason, "redirect") {
		t.Fatalf("status %s %q", st, reason)
	}
	if other.reqs != 0 {
		t.Fatalf("the other host got %d requests, tokens %v", other.reqs, other.tokSeen)
	}
}

// A prefix the token cannot read stops the backend: every read is an error, never "no value", so agents
// do not go on the fallback key.
func TestVaultWrongPrefix(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["root-token-0123456789"] = &fakeToken{}
	f.set("charter/mcp/agents/fallback", map[string]any{"token": "fallback-key-0123456789"})
	s, _, _, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "nope", Token: "root-token-0123456789"})
	own, fb := mustRef(t, "vault:mcp/agents/{agent}#token"), mustRef(t, "vault:mcp/agents/fallback#token")
	_, via, err := s.AgentKey(tenant.Background(), own, &fb, "ticket-triage")
	if err == nil || via || errors.Is(err, ErrNoValue) || !strings.Contains(err.Error(), `prefix "nope"`) {
		t.Fatalf("wrong prefix: %v %v", via, err)
	}
	if st, _ := s.Status(own.Expand("ticket-triage")); st != StatusError {
		t.Fatalf("status %s", st)
	}
}

// Story 3.12: a token by value is renewed at half of its time to live; a token that is not renewable is
// a line in the log and, once it expires, the status error.
func TestVaultTokenRenewal(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["periodic-token-0123456"] = &fakeToken{ttl: 30, renewable: true}
	f.tokens["batch-token-0123456789"] = &fakeToken{ttl: 30}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789"})
	ctx := tenant.Background()
	jira := mustRef(t, "vault:mcp/jira#token")

	s, c, _, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "periodic-token-0123456"})
	if _, err := s.Value(ctx, jira); err != nil {
		t.Fatal(err)
	}
	c.add(14 * time.Second)
	s.vault.tick(ctx)
	if f.renews != 0 {
		t.Fatal("renewed before half of the TTL")
	}
	c.add(time.Second)
	s.vault.tick(ctx)
	if f.renews != 1 {
		t.Fatalf("renewals %d at half of the TTL", f.renews)
	}

	s, c, logs, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "batch-token-0123456789"})
	if _, err := s.Value(ctx, jira); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "not renewable") {
		t.Fatalf("log %s", logs.String())
	}
	f.mu.Lock()
	f.tokens["batch-token-0123456789"].expired = true
	f.mu.Unlock()
	c.add(RefreshPeriod)
	s.Refresh(ctx, nil)
	if st, reason := s.Status(jira); st != StatusError || !strings.Contains(reason, "403") {
		t.Fatalf("expired token: %s %q", st, reason)
	}
	if f.renews != 1 {
		t.Fatal("a token that is not renewable is renewed")
	}
}

// A token of Vault Agent in a file: a new token is read without a restart, every minute and at once
// after 403; the core does not renew it.
func TestVaultTokenFile(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["agent-token-one-012345"] = &fakeToken{ttl: 30, renewable: true}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789"})
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("agent-token-one-012345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, c, _, mask := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", TokenFile: file})
	ctx := tenant.Background()
	jira := mustRef(t, "vault:mcp/jira#token")
	if _, err := s.Value(ctx, jira); err != nil {
		t.Fatal(err)
	}
	// Vault Agent puts a new token, the old one is gone: the next read gets 403 and reads the file again
	f.mu.Lock()
	f.tokens["agent-token-two-012345"] = &fakeToken{ttl: 30, renewable: true}
	delete(f.tokens, "agent-token-one-012345")
	f.mu.Unlock()
	if err := os.WriteFile(file, []byte("agent-token-two-012345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Fresh(ctx, jira); err != nil || v != "jira-token-0123456789" {
		t.Fatalf("after 403 the file is read again: %q %v", v, err)
	}
	if mask.String("agent-token-two-012345") != "[masked]" {
		t.Fatal("a token read from the file is masked")
	}
	// and every minute without a 403
	f.mu.Lock()
	f.tokens["agent-token-three-0123"] = &fakeToken{ttl: 30, renewable: true}
	f.mu.Unlock()
	if err := os.WriteFile(file, []byte("agent-token-three-0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.add(vaultTokenFileEvery)
	s.vault.tick(ctx)
	if _, err := s.Fresh(ctx, jira); err != nil || f.tokSeen[len(f.tokSeen)-1] != "agent-token-three-0123" {
		t.Fatalf("the token of the file every minute: %v, last %q", err, f.tokSeen[len(f.tokSeen)-1])
	}
	c.add(time.Hour)
	s.vault.tick(ctx)
	s.vault.tick(ctx)
	if f.renews != 0 {
		t.Fatal("the core renews a token of Vault Agent")
	}
}

// Vault down at the start: the status is error until it answers, the checks pause from 1 to 60 seconds,
// and the first read after it is back is ok without waiting for the refresh.
func TestVaultUnreachableAtStart(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["root-token-0123456789"] = &fakeToken{}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789"})
	f.setMode("down")
	s, c, _, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "root-token-0123456789"})
	ctx := tenant.Background()
	jira := mustRef(t, "vault:mcp/jira#token")
	if _, err := s.Value(ctx, jira); err == nil {
		t.Fatal("a value while Vault is down")
	}
	if st, _ := s.Status(jira); st != StatusError {
		t.Fatalf("status %s", st)
	}
	var pauses []time.Duration
	for range 9 {
		f.mu.Lock()
		before := f.reqs
		f.mu.Unlock()
		var waited time.Duration
		for {
			c.add(500 * time.Millisecond)
			waited += 500 * time.Millisecond
			s.vault.tick(ctx)
			f.mu.Lock()
			n := f.reqs
			f.mu.Unlock()
			if n > before {
				break
			}
		}
		pauses = append(pauses, waited)
	}
	if pauses[0] > 1500*time.Millisecond || pauses[len(pauses)-1] < 59*time.Second || pauses[len(pauses)-1] > 61*time.Second {
		t.Fatalf("pauses %v", pauses)
	}
	f.setMode("")
	c.add(vaultRetryMax)
	s.vault.tick(ctx)
	c.add(RereadEvery)
	if v, err := s.Value(ctx, jira); err != nil || v != "jira-token-0123456789" {
		t.Fatalf("after Vault is back: %q %v", v, err)
	}
}

// After 401/403 a reference is read again at most once per 10 seconds: a server that keeps refusing
// does not hammer the backend.
func TestRereadLimit(t *testing.T) {
	f, srv := newFakeVault(t)
	f.tokens["root-token-0123456789"] = &fakeToken{}
	f.set("charter/mcp/jira", map[string]any{"token": "jira-token-0123456789"})
	s, c, _, _ := vaultStore(t, VaultConfig{Addr: srv.URL, Prefix: "charter", Token: "root-token-0123456789"})
	ctx := tenant.Background()
	jira := mustRef(t, "vault:mcp/jira#token")
	if _, err := s.Value(ctx, jira); err != nil {
		t.Fatal(err)
	}
	reads := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, tok := range f.tokSeen {
			_ = tok
			n++
		}
		return n
	}
	before := reads()
	s.Reread(ctx, jira)
	s.Reread(ctx, jira)
	c.add(5 * time.Second)
	s.Reread(ctx, jira)
	if got := reads() - before; got != 1 {
		t.Fatalf("rereads within 10 seconds: %d", got)
	}
	c.add(5 * time.Second)
	s.Reread(ctx, jira)
	if got := reads() - before; got != 2 {
		t.Fatalf("rereads after 10 seconds: %d", got)
	}
}
