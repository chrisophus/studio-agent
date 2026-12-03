// Package report formats catalogue items for people and other programs.
package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"example.com/catalog/store"
)

// Looker is the part of a store a report needs.
type Looker interface {
	Lookup(key string) (store.Record, error)
}

type formatter func(l Looker, keys []string) (string, error)

var formatters = map[string]formatter{
	"text": text,
	"csv":  csvFormat,
	"json": jsonFormat,
}

// Formats returns the names Render accepts, sorted.
func Formats() []string {
	names := make([]string, 0, len(formatters))
	for name := range formatters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Render formats the items keys in the named format.
func Render(l Looker, format string, keys []string) (string, error) {
	f, ok := formatters[format]
	if !ok {
		return "", fmt.Errorf("unknown format %q (have %s)", format, strings.Join(Formats(), ", "))
	}
	return f(l, keys)
}

func text(l Looker, keys []string) (string, error) {
	var b strings.Builder
	for _, k := range keys {
		r, err := l.Lookup(k)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%-8s %-16s %4d.%02d %5d\n", r.Key, r.Name, r.Price/100, r.Price%100, r.Qty)
	}
	return b.String(), nil
}

func csvFormat(l Looker, keys []string) (string, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.Write([]string{"key", "name", "price", "qty"})
	for _, k := range keys {
		r, err := l.Lookup(k)
		if err != nil {
			return "", err
		}
		w.Write([]string{r.Key, r.Name, strconv.Itoa(r.Price), strconv.Itoa(r.Qty)})
	}
	w.Flush()
	return buf.String(), w.Error()
}

func jsonFormat(l Looker, keys []string) (string, error) {
	type item struct {
		Key   string `json:"key"`
		Name  string `json:"name"`
		Price int    `json:"price"`
		Qty   int    `json:"qty"`
	}
	items := make([]item, 0, len(keys))
	for _, k := range keys {
		r, err := l.Lookup(k)
		if err != nil {
			return "", err
		}
		items = append(items, item{r.Key, r.Name, r.Price, r.Qty})
	}
	out, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}

// Value is what the stock of keys is worth at full price, in cents.
func Value(l Looker, keys []string) (int, error) {
	sum := 0
	for _, k := range keys {
		r, err := l.Lookup(k)
		if err != nil {
			return 0, err
		}
		sum += r.Price * r.Qty
	}
	return sum, nil
}
