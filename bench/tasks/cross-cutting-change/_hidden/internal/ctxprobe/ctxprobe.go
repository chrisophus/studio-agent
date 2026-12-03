// Package ctxprobe is a fake Store for the hidden tests: it records whether
// every lookup received the context the test passed in.
package ctxprobe

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"example.com/catalog/store"
)

// Key is the context key the tests set.
type Key struct{}

// Value is the value the tests store under Key.
const Value = "probe-7f3a"

// With returns parent carrying Value under Key.
func With(parent context.Context) context.Context {
	return context.WithValue(parent, Key{}, Value)
}

// Store is a Store over fixed records that counts lookups, and lookups whose
// context did not carry Value.
type Store struct {
	recs map[string]store.Record

	mu      sync.Mutex
	calls   int
	missing int
}

// New returns a Store holding recs.
func New(recs ...store.Record) *Store {
	s := &Store{recs: make(map[string]store.Record)}
	for _, r := range recs {
		s.recs[r.Key] = r
	}
	return s
}

// Default returns a Store with a few records: pen (150c, 40), pad (200c, 5),
// ink (90c, 0), nib (20c, 5).
func Default() *Store {
	return New(
		store.Record{Key: "pen", Name: "Pen", Price: 150, Qty: 40},
		store.Record{Key: "pad", Name: "Pad", Price: 200, Qty: 5},
		store.Record{Key: "ink", Name: "Ink", Price: 90, Qty: 0},
		store.Record{Key: "nib", Name: "Nib", Price: 20, Qty: 5},
	)
}

// Lookup records the call and returns the record for key.
func (s *Store) Lookup(ctx context.Context, key string) (store.Record, error) {
	s.mu.Lock()
	s.calls++
	if ctx == nil || ctx.Value(Key{}) != Value {
		s.missing++
	}
	s.mu.Unlock()
	r, ok := s.recs[key]
	if !ok {
		return store.Record{}, fmt.Errorf("ctxprobe: %q: %w", key, store.ErrNotFound)
	}
	return r, nil
}

// Calls returns the number of lookups so far.
func (s *Store) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// Check fails the test if there were no lookups, or if any lookup did not
// receive the test's context.
func (s *Store) Check(t testing.TB, what string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == 0 {
		t.Errorf("%s: the store was never asked", what)
	}
	if s.missing > 0 {
		t.Errorf("%s: %d of %d lookups did not receive the caller's context", what, s.missing, s.calls)
	}
}

var _ store.Store = (*Store)(nil)
