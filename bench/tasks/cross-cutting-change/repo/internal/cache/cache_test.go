package cache

import (
	"fmt"
	"testing"

	"example.com/catalog/store"
)

// countingStore is a fake Store that counts the lookups it serves.
type countingStore struct {
	calls map[string]int
}

func (s *countingStore) Lookup(key string) (store.Record, error) {
	s.calls[key]++
	if key == "missing" {
		return store.Record{}, fmt.Errorf("%s: %w", key, store.ErrNotFound)
	}
	return store.Record{Key: key, Name: "item " + key, Price: 100}, nil
}

var _ store.Store = (*Cache)(nil)

func TestCacheHits(t *testing.T) {
	inner := &countingStore{calls: map[string]int{}}
	c := New(inner)
	for i := 0; i < 3; i++ {
		r, err := c.Lookup("a")
		if err != nil || r.Name != "item a" {
			t.Fatalf("Lookup(a) = %+v, %v", r, err)
		}
	}
	if inner.calls["a"] != 1 {
		t.Errorf("inner store asked %d times for a, want 1", inner.calls["a"])
	}
	if h, m := c.Stats(); h != 2 || m != 1 {
		t.Errorf("Stats = %d hits, %d misses", h, m)
	}
}

func TestCacheMissesNotRemembered(t *testing.T) {
	inner := &countingStore{calls: map[string]int{}}
	c := New(inner)
	c.Lookup("missing")
	c.Lookup("missing")
	if inner.calls["missing"] != 2 {
		t.Errorf("inner store asked %d times for missing, want 2", inner.calls["missing"])
	}
}

func TestWarmAndForget(t *testing.T) {
	inner := &countingStore{calls: map[string]int{}}
	c := New(inner)
	if err := c.Warm([]string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	c.Lookup("a")
	c.Forget("b")
	c.Lookup("b")
	if inner.calls["a"] != 1 || inner.calls["b"] != 2 {
		t.Errorf("inner calls = %v", inner.calls)
	}
	if err := c.Warm([]string{"c", "missing"}); err == nil {
		t.Error("Warm with a missing key gave no error")
	}
}
