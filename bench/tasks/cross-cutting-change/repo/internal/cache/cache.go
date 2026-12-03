// Package cache wraps a Store and remembers the records it has found.
package cache

import (
	"sync"

	"example.com/catalog/store"
)

// Cache is a Store that asks the wrapped Store only once per key. Misses
// are not remembered. It is safe for concurrent use.
type Cache struct {
	inner store.Store

	mu     sync.Mutex
	recs   map[string]store.Record
	hits   int
	misses int
}

// New returns a Cache in front of inner.
func New(inner store.Store) *Cache {
	return &Cache{inner: inner, recs: make(map[string]store.Record)}
}

// Lookup returns the remembered record for key, or asks the wrapped Store.
func (c *Cache) Lookup(key string) (store.Record, error) {
	c.mu.Lock()
	if r, ok := c.recs[key]; ok {
		c.hits++
		c.mu.Unlock()
		return r, nil
	}
	c.misses++
	c.mu.Unlock()
	r, err := c.inner.Lookup(key)
	if err != nil {
		return store.Record{}, err
	}
	c.mu.Lock()
	c.recs[key] = r
	c.mu.Unlock()
	return r, nil
}

// Warm looks up every key so later lookups are served from the cache.
func (c *Cache) Warm(keys []string) error {
	for _, k := range keys {
		if _, err := c.Lookup(k); err != nil {
			return err
		}
	}
	return nil
}

// Forget drops key from the cache.
func (c *Cache) Forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.recs, key)
}

// Stats returns the number of hits and misses so far.
func (c *Cache) Stats() (hits, misses int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}
