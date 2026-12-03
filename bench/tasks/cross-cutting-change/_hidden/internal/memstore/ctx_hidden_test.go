package memstore_test

import (
	"context"
	"testing"

	"example.com/catalog/internal/memstore"
	"example.com/catalog/store"
)

func TestHiddenMemContext(t *testing.T) {
	var s store.Store = memstore.New(store.Record{Key: "a", Name: "Apple"})
	r, err := s.Lookup(context.Background(), "a")
	if err != nil || r.Name != "Apple" {
		t.Errorf("Lookup = %+v, %v", r, err)
	}
}
