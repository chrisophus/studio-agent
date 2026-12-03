// Package memstore is a Store held in memory.
package memstore

import (
	"fmt"
	"sync"

	"example.com/catalog/store"
)

// Mem is an in-memory Store, safe for concurrent use.
type Mem struct {
	mu   sync.RWMutex
	recs map[string]store.Record
}

// New returns a Mem holding recs.
func New(recs ...store.Record) *Mem {
	m := &Mem{recs: make(map[string]store.Record)}
	for _, r := range recs {
		m.recs[r.Key] = r
	}
	return m
}

// Put adds or replaces a record.
func (m *Mem) Put(r store.Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs[r.Key] = r
}

// Lookup returns the record for key.
func (m *Mem) Lookup(key string) (store.Record, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.recs[key]
	if !ok {
		return store.Record{}, fmt.Errorf("memstore: %q: %w", key, store.ErrNotFound)
	}
	return r, nil
}
