package secret

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/tenant"
)

// keepRemoved is how long a value taken away from the set (rotated, deleted) is still masked: what was
// read with it may still be on its way to the journal.
const keepRemoved = 24 * time.Hour

// Set is the current masker of the installation: the values of its settings from the start, and the
// values of secrets as the core reads them. It is safe to use from many goroutines and when nil.
type Set struct {
	m atomic.Pointer[Masker]

	mu      sync.Mutex
	base    []string
	current map[string][]string // values by owner (a secret reference), replaced on a new read
	removed map[string]time.Time
	now     func() time.Time
	// orgOf is the organization of an owner whose values are of one (spec 022): an access an owner
	// entered; an owner not here is of the installation. removedOrg keeps it for the values removed.
	orgOf      map[string]uuid.UUID
	removedOrg map[string]uuid.UUID
	// byOrg are the maskers of organizations built since the last change: the values of the
	// installation and of the organization, not of another one
	byOrg map[uuid.UUID]*Masker
}

// NewSet returns a set that masks the base values: settings of the installation, from the start.
func NewSet(base []string) *Set {
	s := &Set{base: slices.Clone(base), current: map[string][]string{}, removed: map[string]time.Time{}, now: time.Now,
		orgOf: map[string]uuid.UUID{}, removedOrg: map[string]uuid.UUID{}, byOrg: map[uuid.UUID]*Masker{}}
	s.rebuild()
	return s
}

// String returns text with the secrets masked.
func (s *Set) String(text string) string {
	if s == nil {
		return text
	}
	return s.m.Load().String(text)
}

// Mask is String.
func (s *Set) Mask(text string) string { return s.String(text) }

// JSON returns the document with the secrets masked.
func (s *Set) JSON(doc json.RawMessage) json.RawMessage {
	if s == nil || len(doc) == 0 {
		return doc
	}
	return s.m.Load().JSON(doc)
}

// Add masks more values from now on; they stay for the life of the process.
func (s *Set) Add(values ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	added := false
	for _, v := range values {
		if len(v) >= minLen && !slices.Contains(s.base, v) {
			s.base = append(s.base, v)
			added = true
		}
	}
	if added {
		s.rebuildLocked()
	}
}

// Put sets the values an owner (a secret reference) of the installation holds now. A value the owner
// held before and holds no more is still masked for 24 hours.
func (s *Set) Put(owner string, values ...string) { s.PutIn(uuid.Nil, owner, values...) }

// PutIn is Put for an owner of organization org (uuid.Nil: of the installation): its values are masked
// in the log of the core and in the work of org, not in the work of another organization – there a
// masked value would tell that it is a secret of someone (spec 022, FR-081).
func (s *Set) PutIn(org uuid.UUID, owner string, values ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if org == uuid.Nil {
		delete(s.orgOf, owner)
	} else {
		s.orgOf[owner] = org
	}
	for _, old := range s.current[owner] {
		if !slices.Contains(values, old) {
			s.removed[old] = now
			if org != uuid.Nil {
				s.removedOrg[old] = org
			}
		}
	}
	var keep []string
	for _, v := range values {
		if len(v) >= minLen {
			keep = append(keep, v)
			delete(s.removed, v)
			delete(s.removedOrg, v)
		}
	}
	if slices.Equal(keep, s.current[owner]) {
		return
	}
	if len(keep) == 0 {
		delete(s.current, owner)
	} else {
		s.current[owner] = keep
	}
	s.rebuildLocked()
}

func (s *Set) rebuild() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rebuildLocked()
}

func (s *Set) rebuildLocked() {
	now := s.now()
	all := slices.Clone(s.base)
	for _, vs := range s.current {
		all = append(all, vs...)
	}
	for v, at := range s.removed {
		if now.Sub(at) > keepRemoved {
			delete(s.removed, v)
			delete(s.removedOrg, v)
			continue
		}
		all = append(all, v)
	}
	s.m.Store(New(all))
	clear(s.byOrg)
}

// Core is the masker of the log of the core: every value, of any organization.
func (s *Set) Core() *Masker {
	if s == nil {
		return nil
	}
	return s.m.Load()
}

// For is the masker of the work of org: the values of the installation and of org. uuid.Nil (work
// without an organization: an installation of one) is Core.
func (s *Set) For(org uuid.UUID) *Masker {
	if s == nil {
		return nil
	}
	if org == uuid.Nil {
		return s.Core()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.byOrg[org]; ok {
		return m
	}
	mine := func(o uuid.UUID, ok bool) bool { return !ok || o == org }
	all := slices.Clone(s.base)
	for owner, vs := range s.current {
		if mine(s.orgOf[owner], s.orgOf[owner] != uuid.Nil) {
			all = append(all, vs...)
		}
	}
	for v := range s.removed {
		o, ok := s.removedOrg[v]
		if mine(o, ok) {
			all = append(all, v)
		}
	}
	m := New(all)
	s.byOrg[org] = m
	return m
}

// In is the masker of the work of ctx: For its organization.
func (s *Set) In(ctx context.Context) *Masker { return s.For(tenant.Org(ctx)) }

// SetClock replaces the clock, for tests.
func (s *Set) SetClock(now func() time.Time) {
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}
