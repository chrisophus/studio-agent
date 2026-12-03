// Package validate checks keys and order lines before they are used.
package validate

import (
	"errors"
	"fmt"
	"strings"

	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

// MaxQty is the largest quantity one line may ask for.
const MaxQty = 1000

// Key checks the form of a key: 1 to 32 lower-case letters, digits or '-'.
func Key(key string) error {
	if key == "" || len(key) > 32 {
		return fmt.Errorf("key %q: must be 1 to 32 characters", key)
	}
	if strings.Trim(key, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return fmt.Errorf("key %q: only a-z, 0-9 and - are allowed", key)
	}
	return nil
}

// Lines checks that every line has a well-formed key known to the store and
// a quantity from 1 to MaxQty, and that no key appears twice.
func Lines(s store.Store, lines []pricing.Line) error {
	if len(lines) == 0 {
		return errors.New("no lines")
	}
	seen := make(map[string]bool)
	for i, l := range lines {
		if l.Qty < 1 || l.Qty > MaxQty {
			return fmt.Errorf("line %d: quantity %d out of range", i+1, l.Qty)
		}
		if seen[l.Key] {
			return fmt.Errorf("line %d: %s appears twice", i+1, l.Key)
		}
		seen[l.Key] = true
		if err := checkKey(s, l.Key); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
	}
	return nil
}

// checkKey checks key's form, then that the store knows it.
func checkKey(s store.Store, key string) error {
	if err := Key(key); err != nil {
		return err
	}
	if _, err := s.Lookup(key); err != nil {
		return fmt.Errorf("key %q: %w", key, err)
	}
	return nil
}

// PriceAtMost checks that a unit of key costs at most max cents.
func PriceAtMost(s store.Store, key string, max int) error {
	r, err := s.Lookup(key)
	if err != nil {
		return err
	}
	if r.Price > max {
		return fmt.Errorf("%s costs %d, more than %d", key, r.Price, max)
	}
	return nil
}
