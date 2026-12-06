package secret

import (
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"time"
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
}

// NewSet returns a set that masks the base values: settings of the installation, from the start.
func NewSet(base []string) *Set {
	s := &Set{base: slices.Clone(base), current: map[string][]string{}, removed: map[string]time.Time{}, now: time.Now}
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

// Put sets the values an owner (a secret reference) holds now. A value the owner held before and holds
// no more is still masked for 24 hours.
func (s *Set) Put(owner string, values ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, old := range s.current[owner] {
		if !slices.Contains(values, old) {
			s.removed[old] = now
		}
	}
	var keep []string
	for _, v := range values {
		if len(v) >= minLen {
			keep = append(keep, v)
			delete(s.removed, v)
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
			continue
		}
		all = append(all, v)
	}
	s.m.Store(New(all))
}

// SetClock replaces the clock, for tests.
func (s *Set) SetClock(now func() time.Time) {
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}
