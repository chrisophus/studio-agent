// Package filestore is a Store backed by a tab-separated text file with one
// record per line: key, name, price in cents, quantity. Blank lines and lines
// starting with # are ignored. The file is read on every lookup, so edits to
// it are seen at once.
package filestore

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"

	"example.com/catalog/store"
)

// File is a Store reading the file at Path.
type File struct {
	Path string
}

// New returns a File reading path. The file is not opened until a lookup.
func New(path string) *File { return &File{Path: path} }

// Lookup scans the file for key.
func (f *File) Lookup(key string) (store.Record, error) {
	fh, err := os.Open(f.Path)
	if err != nil {
		return store.Record{}, err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, key+"\t") {
			continue
		}
		r, err := parse(line)
		if err != nil {
			return store.Record{}, fmt.Errorf("%s:%d: %w", f.Path, n, err)
		}
		return r, nil
	}
	if err := sc.Err(); err != nil {
		return store.Record{}, err
	}
	return store.Record{}, fmt.Errorf("filestore: %q: %w", key, store.ErrNotFound)
}

func parse(line string) (store.Record, error) {
	f := strings.Split(line, "\t")
	if len(f) != 4 {
		return store.Record{}, fmt.Errorf("want 4 fields, got %d", len(f))
	}
	price, err := strconv.Atoi(f[2])
	if err != nil {
		return store.Record{}, fmt.Errorf("price: %w", err)
	}
	qty, err := strconv.Atoi(f[3])
	if err != nil {
		return store.Record{}, fmt.Errorf("qty: %w", err)
	}
	return store.Record{Key: f[0], Name: f[1], Price: price, Qty: qty}, nil
}

// Write writes recs to path in the format File reads.
func Write(path string, recs []store.Record) error {
	var b strings.Builder
	b.WriteString("# key\tname\tprice\tqty\n")
	for _, r := range recs {
		fmt.Fprintf(&b, "%s\t%s\t%d\t%d\n", r.Key, r.Name, r.Price, r.Qty)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
