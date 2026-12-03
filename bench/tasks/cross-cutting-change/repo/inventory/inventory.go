// Package inventory answers questions about what is in stock.
package inventory

import (
	"fmt"
	"sort"
	"sync"

	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

// InStock reports whether at least qty units of key are in stock.
func InStock(s store.Store, key string, qty int) (bool, error) {
	r, err := s.Lookup(key)
	if err != nil {
		return false, err
	}
	return r.Qty >= qty, nil
}

// Shortfall returns the keys of the lines that cannot be filled from stock,
// in the order of lines.
func Shortfall(s store.Store, lines []pricing.Line) ([]string, error) {
	var short []string
	for _, l := range lines {
		ok, err := InStock(s, l.Key, l.Qty)
		if err != nil {
			return nil, err
		}
		if !ok {
			short = append(short, l.Key)
		}
	}
	return short, nil
}

// CheckAll returns the stock of every key, looking them up concurrently.
// If any lookup fails, one of the errors is returned.
func CheckAll(s store.Store, keys []string) (map[string]int, error) {
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		stock    = make(map[string]int, len(keys))
		firstErr error
	)
	for _, k := range keys {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			r, err := s.Lookup(k)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("check %s: %w", k, err)
				}
				return
			}
			stock[k] = r.Qty
		}(k)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return stock, nil
}

// LowStock returns the keys with fewer than threshold units in stock, the
// lowest stock first (ties by key).
func LowStock(s store.Store, keys []string, threshold int) ([]string, error) {
	var lookupErr error
	qty := func(k string) int {
		r, err := s.Lookup(k)
		if err != nil && lookupErr == nil {
			lookupErr = err
		}
		return r.Qty
	}
	have := make(map[string]int)
	var low []string
	for _, k := range keys {
		q := qty(k)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if q < threshold {
			have[k] = q
			low = append(low, k)
		}
	}
	sort.Slice(low, func(i, j int) bool {
		if have[low[i]] != have[low[j]] {
			return have[low[i]] < have[low[j]]
		}
		return low[i] < low[j]
	})
	return low, nil
}
