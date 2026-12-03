package filestore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"example.com/catalog/store"
)

var _ store.Store = (*File)(nil)

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cat.tsv")
	recs := []store.Record{{Key: "a", Name: "Apple", Price: 50, Qty: 3}, {Key: "ab", Name: "Abacus", Price: 900, Qty: 1}}
	if err := Write(path, recs); err != nil {
		t.Fatal(err)
	}
	f := New(path)
	for _, want := range recs {
		got, err := f.Lookup(want.Key)
		if err != nil || got != want {
			t.Errorf("Lookup(%s) = %+v, %v; want %+v", want.Key, got, err, want)
		}
	}
	if _, err := f.Lookup("b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Lookup(b): err = %v", err)
	}
}

func TestFileBadLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cat.tsv")
	if err := os.WriteFile(path, []byte("a\tApple\tfifty\t3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(path).Lookup("a"); err == nil {
		t.Error("a bad price gave no error")
	}
}

func TestFileMissing(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "nope.tsv")).Lookup("a"); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing file: err = %v", err)
	}
}
