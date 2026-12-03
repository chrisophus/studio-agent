package pricing

import (
	"errors"
	"fmt"
	"testing"

	"example.com/catalog/store"
)

// fakeStore is a Store over a map that records the keys asked for.
type fakeStore struct {
	recs  map[string]store.Record
	asked []string
}

func (f *fakeStore) Lookup(key string) (store.Record, error) {
	f.asked = append(f.asked, key)
	r, ok := f.recs[key]
	if !ok {
		return store.Record{}, fmt.Errorf("%s: %w", key, store.ErrNotFound)
	}
	return r, nil
}

func newFake() *fakeStore {
	return &fakeStore{recs: map[string]store.Record{
		"pen": {Key: "pen", Name: "Pen", Price: 150, Qty: 40},
		"pad": {Key: "pad", Name: "Pad", Price: 200, Qty: 5},
		"ink": {Key: "ink", Name: "Ink", Price: 90, Qty: 0},
	}}
}

func TestQuote(t *testing.T) {
	s := newFake()
	if got, err := Quote(s, "pen", 2); err != nil || got != 300 {
		t.Errorf("Quote(pen, 2) = %d, %v", got, err)
	}
	if got, err := Quote(s, "pad", 10); err != nil || got != 1800 {
		t.Errorf("Quote(pad, 10) = %d, %v", got, err)
	}
	if _, err := Quote(s, "nib", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Quote(nib): err = %v", err)
	}
	if _, err := Quote(s, "pen", -1); err == nil {
		t.Error("a negative quantity gave no error")
	}
}

func TestTotal(t *testing.T) {
	s := newFake()
	got, err := Total(s, []Line{{"pen", 2}, {"pad", 10}})
	if err != nil || got != 2100 {
		t.Errorf("Total = %d, %v", got, err)
	}
	if len(s.asked) != 2 {
		t.Errorf("asked for %v", s.asked)
	}
}

func TestCheapest(t *testing.T) {
	s := newFake()
	r, err := Cheapest(s, []string{"pen", "nib", "ink", "pad"})
	if err != nil || r.Key != "ink" {
		t.Errorf("Cheapest = %+v, %v", r, err)
	}
	if _, err := Cheapest(s, []string{"nib"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Cheapest(nib): err = %v", err)
	}
}

func TestDifference(t *testing.T) {
	if d, err := Difference(newFake(), "pad", "pen"); err != nil || d != 50 {
		t.Errorf("Difference = %d, %v", d, err)
	}
}
