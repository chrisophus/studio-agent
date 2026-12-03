// Package store defines the catalogue's records and the Store interface
// every backend implements.
package store

import (
	"errors"
	"fmt"
)

// Record is one catalogue item.
type Record struct {
	Key   string
	Name  string
	Price int // cents per unit
	Qty   int // units in stock
}

// ErrNotFound is returned (possibly wrapped) by Lookup for an unknown key.
var ErrNotFound = errors.New("store: not found")

// Store looks records up by key.
type Store interface {
	// Lookup returns the record for key, or an error wrapping ErrNotFound.
	Lookup(key string) (Record, error)
}

// LookupAll looks up every key in order and stops at the first error.
func LookupAll(s Store, keys []string) ([]Record, error) {
	recs := make([]Record, 0, len(keys))
	for _, k := range keys {
		r, err := s.Lookup(k)
		if err != nil {
			return nil, fmt.Errorf("lookup %q: %w", k, err)
		}
		recs = append(recs, r)
	}
	return recs, nil
}

// Exists reports whether key is in the store. Errors other than
// ErrNotFound are returned.
func Exists(s Store, key string) (bool, error) {
	_, err := s.Lookup(key)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
