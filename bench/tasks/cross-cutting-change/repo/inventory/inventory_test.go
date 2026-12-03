package inventory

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
		store.Record{Key: "ink", Name: "Ink", Price: 90, Qty: 0},
		store.Record{Key: "nib", Name: "Nib", Price: 20, Qty: 5},
	)
}

func TestInStock(t *testing.T) {
	s := testStore()
	if ok, err := InStock(s, "pad", 5); !ok || err != nil {
		t.Errorf("InStock(pad, 5) = %v, %v", ok, err)
	}
	if ok, err := InStock(s, "pad", 6); ok || err != nil {
		t.Errorf("InStock(pad, 6) = %v, %v", ok, err)
	}
	if _, err := InStock(s, "cap", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("InStock(cap): err = %v", err)
	}
}

func TestShortfall(t *testing.T) {
	short, err := Shortfall(testStore(), []pricing.Line{{Key: "pen", Qty: 3}, {Key: "ink", Qty: 1}, {Key: "pad", Qty: 6}})
	if err != nil || !reflect.DeepEqual(short, []string{"ink", "pad"}) {
		t.Errorf("Shortfall = %v, %v", short, err)
	}
}

func TestCheckAll(t *testing.T) {
	got, err := CheckAll(testStore(), []string{"pen", "ink", "nib"})
	want := map[string]int{"pen": 40, "ink": 0, "nib": 5}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("CheckAll = %v, %v", got, err)
	}
	if _, err := CheckAll(testStore(), []string{"pen", "cap"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CheckAll with cap: err = %v", err)
	}
}

func TestLowStock(t *testing.T) {
	got, err := LowStock(testStore(), []string{"pen", "pad", "ink", "nib"}, 10)
	if err != nil || !reflect.DeepEqual(got, []string{"ink", "nib", "pad"}) {
		t.Errorf("LowStock = %v, %v", got, err)
	}
}
