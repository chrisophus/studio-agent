package validate

import (
	"errors"
	"testing"

	"example.com/catalog/internal/memstore"
	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

func TestKey(t *testing.T) {
	for _, k := range []string{"pen", "a-4"} {
		if err := Key(k); err != nil {
			t.Errorf("Key(%q) = %v", k, err)
		}
	}
	for _, k := range []string{"", "Pen", "a b", "abcdefghijabcdefghijabcdefghijabc"} {
		if err := Key(k); err == nil {
			t.Errorf("Key(%q) gave no error", k)
		}
	}
}

func TestLines(t *testing.T) {
	s := memstore.New(store.Record{Key: "pen", Price: 150}, store.Record{Key: "pad", Price: 200})
	if err := Lines(s, []pricing.Line{{Key: "pen", Qty: 1}, {Key: "pad", Qty: 2}}); err != nil {
		t.Errorf("good lines: %v", err)
	}
	if err := Lines(s, []pricing.Line{{Key: "pen", Qty: 1}, {Key: "ink", Qty: 2}}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown key: err = %v", err)
	}
	bad := [][]pricing.Line{
		nil,
		{{Key: "pen", Qty: 0}},
		{{Key: "pen", Qty: MaxQty + 1}},
		{{Key: "pen", Qty: 1}, {Key: "pen", Qty: 1}},
		{{Key: "Pen", Qty: 1}},
	}
	for _, lines := range bad {
		if err := Lines(s, lines); err == nil {
			t.Errorf("Lines(%v) gave no error", lines)
		}
	}
}

func TestPriceAtMost(t *testing.T) {
	s := memstore.New(store.Record{Key: "pen", Price: 150})
	if err := PriceAtMost(s, "pen", 150); err != nil {
		t.Error(err)
	}
	if err := PriceAtMost(s, "pen", 149); err == nil {
		t.Error("over the limit gave no error")
	}
}
