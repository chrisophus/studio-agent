// Package order builds and places customer orders.
package order

import (
	"errors"
	"fmt"
	"strings"

	"example.com/catalog/internal/validate"
	"example.com/catalog/inventory"
	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

// ErrShort is returned by Place when some lines cannot be filled from stock.
var ErrShort = errors.New("not enough stock")

// Order is a placed order.
type Order struct {
	Lines []pricing.Line
	Total int // cents
}

// Builder collects lines for an order against a store.
type Builder struct {
	store.Store
	lines []pricing.Line
}

// NewBuilder returns an empty Builder using s.
func NewBuilder(s store.Store) *Builder { return &Builder{Store: s} }

// Add adds qty units of key, merging with an earlier line for the same key.
// It fails for a key the store does not know.
func (b *Builder) Add(key string, qty int) error {
	if _, err := b.Lookup(key); err != nil {
		return fmt.Errorf("add %s: %w", key, err)
	}
	for i := range b.lines {
		if b.lines[i].Key == key {
			b.lines[i].Qty += qty
			return nil
		}
	}
	b.lines = append(b.lines, pricing.Line{Key: key, Qty: qty})
	return nil
}

// Lines returns a copy of the lines added so far.
func (b *Builder) Lines() []pricing.Line {
	return append([]pricing.Line(nil), b.lines...)
}

// Place validates the lines, checks the stock and prices the order.
func (b *Builder) Place() (Order, error) {
	if err := validate.Lines(b.Store, b.lines); err != nil {
		return Order{}, err
	}
	short, err := inventory.Shortfall(b.Store, b.lines)
	if err != nil {
		return Order{}, err
	}
	if len(short) > 0 {
		return Order{}, fmt.Errorf("%w: %s", ErrShort, strings.Join(short, ", "))
	}
	total, err := pricing.Total(b.Store, b.lines)
	if err != nil {
		return Order{}, err
	}
	return Order{Lines: b.Lines(), Total: total}, nil
}

// Describe returns one line of text per order line, naming the item.
func Describe(s store.Store, o Order) ([]string, error) {
	out := make([]string, 0, len(o.Lines))
	for _, l := range o.Lines {
		r, err := s.Lookup(l.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("%d x %s", l.Qty, r.Name))
	}
	return out, nil
}
