package memstore

import (
	"errors"
	"testing"

	"example.com/catalog/store"
)

var _ store.Store = (*Mem)(nil)

func TestMem(t *testing.T) {
	m := New(store.Record{Key: "a", Name: "Apple", Price: 50, Qty: 3})
	r, err := m.Lookup("a")
	if err != nil || r.Name != "Apple" {
		t.Fatalf("Lookup(a) = %+v, %v", r, err)
	}
	m.Put(store.Record{Key: "a", Name: "Apricot"})
	if r, _ := m.Lookup("a"); r.Name != "Apricot" {
		t.Errorf("after Put, Lookup(a) = %+v", r)
	}
	if _, err := m.Lookup("b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Lookup(b): err = %v", err)
	}
}
