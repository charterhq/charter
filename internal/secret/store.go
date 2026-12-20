package secret

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ErrNoValue is the backend saying there is no value (no variable, no file, no record, 404): a
// fallback may apply. Any other error is a failure, and a fallback never applies.
var ErrNoValue = errors.New("no value")

// ErrTooShort is a value shorter than 8 characters: it could not be masked, so it is never used.
var ErrTooShort = errors.New("the value is shorter than 8 characters")

// Statuses of a secret.
const (
	StatusOK        = "ok"
	StatusError     = "error"
	StatusMissing   = "missing"
	StatusUnchecked = "unchecked"
	StatusUnknown   = "unknown"
)

// Store timing.
const (
	readTimeout   = 5 * time.Second
	RefreshPeriod = 5 * time.Minute
	// RereadEvery bounds how often one reference is read again past the cache: after 401/403 of a
	// server, or on use while its last read failed without a value.
	RereadEvery = 10 * time.Second
)

// MinValueLen is the shortest value of a secret the core accepts: a shorter one could not be masked.
const MinValueLen = minLen

// backend reads one reference.
type backend interface {
	Read(ctx context.Context, r Ref) (string, error)
}

// StoreConfig of a Store.
type StoreConfig struct {
	// Dir is CHARTER_SECRETS_DIR; empty turns the file backend off.
	Dir string
	// Masker gets every value before it is used.
	Masker *Set
	Log    *slog.Logger
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// Vault turns the vault backend on; nil leaves it off.
	Vault *VaultConfig
	// Values is the db backend; nil (no CHARTER_SECRETS_KEY) leaves it off.
	Values *Values
}

// Store reads values of secrets and keeps them in a cache of the replica.
type Store struct {
	backends map[string]backend
	vault    *vaultBackend
	mask     *Set
	log      *slog.Logger
	now      func() time.Time

	mu     sync.Mutex
	cache  map[string]*entry
	reread map[string]time.Time // the last read past the cache, by reference
}

// entry is what the store knows of one reference (an expanded one for a template).
type entry struct {
	value  string // the last good value; "" when none
	status string
	reason string
	short  bool
	readAt time.Time
}

// NewStore returns a store over the backends this core version reads.
func NewStore(cfg StoreConfig) (*Store, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	file := fileBackend{}
	if cfg.Dir != "" {
		root, err := os.OpenRoot(cfg.Dir)
		if err != nil {
			return nil, fmt.Errorf("CHARTER_SECRETS_DIR: %w", err)
		}
		file.root = root
	}
	s := &Store{backends: map[string]backend{BackendEnv: envBackend{}, BackendFile: file},
		mask: cfg.Masker, log: cfg.Log, now: cfg.Now, cache: map[string]*entry{}, reread: map[string]time.Time{}}
	if cfg.Vault != nil {
		s.vault = newVault(*cfg.Vault, cfg.Masker, cfg.Log, cfg.Now)
		s.backends[BackendVault] = s.vault
	}
	if cfg.Values != nil {
		s.backends[BackendDB] = cfg.Values
	}
	return s, nil
}

// On says whether the store reads the backend: file needs CHARTER_SECRETS_DIR, vault CHARTER_VAULT_ADDR,
// db CHARTER_SECRETS_KEY.
func (s *Store) On(b string) bool {
	if s == nil {
		return false
	}
	switch b {
	case BackendEnv:
		return true
	case BackendFile:
		f, _ := s.backends[BackendFile].(fileBackend)
		return f.root != nil
	case BackendVault:
		return s.vault != nil
	case BackendDB:
		_, ok := s.backends[BackendDB]
		return ok
	}
	return false
}

// Value returns the value of an expanded reference: from the cache, or read now on a miss (5 seconds).
// ErrNoValue means the backend has none; any other error is a failure.
func (s *Store) Value(ctx context.Context, r Ref) (string, error) {
	if r.Template {
		return "", fmt.Errorf("%s: a template is read per agent", r)
	}
	s.mu.Lock()
	e := s.cache[r.Canonical()]
	// a failed read without a value is tried again on use: a backend that was down comes back before
	// the next refresh
	retry := e != nil && e.value == "" && e.status == StatusError && !e.short && s.dueLocked(r.Canonical(), e.readAt)
	s.mu.Unlock()
	if e == nil || retry {
		e = s.read(ctx, r)
	}
	return e.result()
}

// dueLocked says whether a reference may be read past the cache now: at most once per RereadEvery.
func (s *Store) dueLocked(key string, readAt time.Time) bool {
	last := readAt
	if t := s.reread[key]; t.After(last) {
		last = t
	}
	if s.now().Sub(last) < RereadEvery {
		return false
	}
	s.reread[key] = s.now()
	return true
}

// Reread reads the references again past the cache after a server refused their key (401/403), at most
// once per RereadEvery per reference: a key rotated in the backend is used at once.
func (s *Store) Reread(ctx context.Context, refs ...Ref) {
	for _, r := range refs {
		if r.Template {
			continue
		}
		s.mu.Lock()
		// counted from the last reread only: a key read a moment ago by a call is what the server refused
		due := s.dueLocked(r.Canonical(), time.Time{})
		s.mu.Unlock()
		if due {
			s.read(ctx, r)
		}
	}
}

// result is what a reader of the entry gets: the value, "no value" or the failure.
func (e *entry) result() (string, error) {
	switch {
	case e.value != "":
		return e.value, nil
	case e.status == StatusMissing:
		return "", ErrNoValue
	case e.short:
		return "", fmt.Errorf("%w: %s", ErrTooShort, e.reason)
	}
	return "", errors.New(e.reason)
}

// read reads a reference now and keeps what it learned. A failure keeps the last good value; "no value"
// drops it; a value shorter than 8 characters is never used.
func (s *Store) read(ctx context.Context, r Ref) *entry {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	b, ok := s.backends[r.Backend]
	var v string
	err := r.Supported()
	if err == nil && !ok {
		err = fmt.Errorf("backend %s is off", r.Backend)
	}
	var org uuid.UUID // the organization of the value; uuid.Nil – of the installation
	if err == nil {
		if or, ok := b.(interface {
			ReadOrg(context.Context, Ref) (string, uuid.UUID, error)
		}); ok {
			v, org, err = or.ReadOrg(ctx, r)
		} else {
			v, err = b.Read(ctx, r)
		}
	}
	key := r.Canonical()
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.cache[key]
	e := &entry{readAt: s.now()}
	switch {
	case err == nil && len(v) < MinValueLen:
		e.status, e.reason, e.short = StatusError, fmt.Sprintf("the value of %s is shorter than %d characters, not used", key, MinValueLen), true
	case err == nil:
		e.status, e.value = StatusOK, v
		s.mask.PutIn(org, key, v) // masked before it leaves in a request
	case errors.Is(err, ErrNoValue):
		e.status, e.reason = StatusMissing, key+": no value"
		s.mask.Put(key)
	default:
		e.status, e.reason = StatusError, s.mask.String(err.Error())
		if prev != nil {
			e.value = prev.value // the last value holds while the backend fails
		}
	}
	if e.status != StatusOK && (prev == nil || prev.status != e.status || prev.reason != e.reason) {
		s.log.Warn("secret not read", "ref", key, "status", e.status, "reason", e.reason)
	}
	s.cache[key] = e
	return e
}

// Fresh reads an expanded reference now, past the cache, and keeps what it learned.
func (s *Store) Fresh(ctx context.Context, r Ref) (string, error) {
	return s.read(ctx, r).result()
}

// Status returns what the store knows of an expanded reference; "unknown" before the first read.
func (s *Store) Status(r Ref) (status, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.cache[r.Canonical()]; e != nil {
		return e.status, e.reason
	}
	return StatusUnknown, ""
}

// Load reads the references not yet in the cache, before a new snapshot of the registry swaps in:
// a new server is seen only with its key read. Templates are read per agent when used.
func (s *Store) Load(ctx context.Context, refs []Ref) {
	for _, r := range refs {
		if r.Template {
			continue
		}
		s.mu.Lock()
		e := s.cache[r.Canonical()]
		s.mu.Unlock()
		if e == nil {
			s.read(ctx, r)
		}
	}
}

// Refresh reads again every reference read before, and forgets those the registry no longer names.
func (s *Store) Refresh(ctx context.Context, keep func(canonical string) bool) {
	s.mu.Lock()
	var refs []Ref
	for key := range s.cache {
		if keep != nil && !keep(key) {
			delete(s.cache, key)
			continue
		}
		if r, err := ParseRef(key); err == nil {
			refs = append(refs, r)
		}
	}
	s.mu.Unlock()
	for _, r := range refs {
		s.read(ctx, r)
	}
}

// RefreshBackend reads again every reference of one backend read before: a value written on another
// replica is used here once the registry says values changed.
func (s *Store) RefreshBackend(ctx context.Context, backend string) {
	s.mu.Lock()
	var refs []Ref
	for key := range s.cache {
		if r, err := ParseRef(key); err == nil && r.Backend == backend {
			refs = append(refs, r)
		}
	}
	s.mu.Unlock()
	for _, r := range refs {
		s.read(ctx, r)
	}
}

// Run refreshes the cache every 5 minutes until ctx ends, and keeps the vault backend: its checks,
// its token file and renewals.
func (s *Store) Run(ctx context.Context, keep func(canonical string) bool) {
	if s.vault != nil {
		go s.vault.run(ctx)
	}
	t := time.NewTicker(RefreshPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Refresh(ctx, keep)
		}
	}
}

// AgentKey reads the key of an agent by a template reference, lazily: the agent's own value, else the
// fallback when the backend has none for the agent. A failure to read the own value never falls back.
// fallback is nil without one. viaFallback says the fallback answered.
func (s *Store) AgentKey(ctx context.Context, own Ref, fallback *Ref, agent string) (value string, viaFallback bool, err error) {
	v, err := s.Value(ctx, own.Expand(agent))
	if err == nil || !errors.Is(err, ErrNoValue) {
		return v, false, err
	}
	if fallback == nil {
		return "", false, err
	}
	v, err = s.Value(ctx, *fallback)
	return v, err == nil, err
}
