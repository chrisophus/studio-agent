package order

import (
	"errors"
	"reflect"
	"testing"

	"example.com/catalog/internal/memstore"
	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

func testStore() *memstore.Mem {
	return memstore.New(
		store.Record{Key: "pen", Name: "Pen", Price: 150, Qty: 40},
		store.Record{Key: "pad", Name: "Pad", Price: 200, Qty: 5},
	)
}

func TestPlace(t *testing.T) {
	s := testStore()
	b := NewBuilder(s)
	if err := b.Add("pen", 4); err != nil {
		t.Fatal(err)
	}
	if err := b.Add("pad", 1); err != nil {
		t.Fatal(err)
	}
	if err := b.Add("pen", 6); err != nil {
		t.Fatal(err)
	}
	o, err := b.Place()
	if err != nil {
		t.Fatal(err)
	}
	if want := []pricing.Line{{Key: "pen", Qty: 10}, {Key: "pad", Qty: 1}}; !reflect.DeepEqual(o.Lines, want) {
		t.Errorf("lines = %v, want %v", o.Lines, want)
	}
	if o.Total != 1350+200 {
		t.Errorf("total = %d", o.Total)
	}
	desc, err := Describe(s, o)
	if err != nil || !reflect.DeepEqual(desc, []string{"10 x Pen", "1 x Pad"}) {
		t.Errorf("Describe = %q, %v", desc, err)
	}
}

func TestAddUnknown(t *testing.T) {
	if err := NewBuilder(testStore()).Add("ink", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Add(ink): err = %v", err)
	}
}

func TestPlaceShort(t *testing.T) {
	b := NewBuilder(testStore())
	b.Add("pad", 6)
	if _, err := b.Place(); !errors.Is(err, ErrShort) {
		t.Errorf("Place: err = %v", err)
	}
}

func TestPlaceEmpty(t *testing.T) {
	if _, err := NewBuilder(testStore()).Place(); err == nil {
		t.Error("an empty order was placed")
	}
}
