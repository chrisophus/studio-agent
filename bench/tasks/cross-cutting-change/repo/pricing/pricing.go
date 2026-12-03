// Package pricing works out what catalogue items cost, in cents.
package pricing

import (
	"errors"
	"fmt"

	"example.com/catalog/store"
)

// Line is a quantity of one item.
type Line struct {
	Key string
	Qty int
}

// BulkQty is the quantity from which BulkDiscount applies.
const BulkQty = 10

// BulkDiscount is the discount in percent for a line of BulkQty or more.
const BulkDiscount = 10

// Discounted applies the bulk discount to qty units at unit cents.
func Discounted(unit, qty int) int {
	total := unit * qty
	if qty >= BulkQty {
		total -= total * BulkDiscount / 100
	}
	return total
}

// Quote is the price of qty units of the item key.
func Quote(s store.Store, key string, qty int) (int, error) {
	if qty < 0 {
		return 0, fmt.Errorf("quote %s: negative quantity %d", key, qty)
	}
	r, err := s.Lookup(key)
	if err != nil {
		return 0, fmt.Errorf("quote %s: %w", key, err)
	}
	return Discounted(r.Price, qty), nil
}

// Total is the price of all lines together.
func Total(s store.Store, lines []Line) (int, error) {
	sum := 0
	for _, l := range lines {
		p, err := Quote(s, l.Key, l.Qty)
		if err != nil {
			return 0, err
		}
		sum += p
	}
	return sum, nil
}

// Cheapest returns the record with the lowest unit price among keys. Unknown
// keys are skipped; it fails only if none of the keys is known.
func Cheapest(s store.Store, keys []string) (store.Record, error) {
	var best store.Record
	found := false
	for _, k := range keys {
		r, err := s.Lookup(k)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Record{}, err
		}
		if !found || r.Price < best.Price {
			best, found = r, true
		}
	}
	if !found {
		return store.Record{}, fmt.Errorf("cheapest of %v: %w", keys, store.ErrNotFound)
	}
	return best, nil
}

// Difference is how many cents a unit of a costs more than a unit of b.
func Difference(s store.Store, a, b string) (int, error) {
	ra, err := s.Lookup(a)
	if err != nil {
		return 0, err
	}
	rb, err := s.Lookup(b)
	if err != nil {
		return 0, err
	}
	return ra.Price - rb.Price, nil
}
