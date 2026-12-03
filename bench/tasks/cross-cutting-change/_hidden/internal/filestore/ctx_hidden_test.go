package filestore_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"example.com/catalog/internal/filestore"
	"example.com/catalog/store"
)

func TestHiddenFileContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cat.tsv")
	if err := filestore.Write(path, []store.Record{{Key: "a", Name: "Apple", Price: 5, Qty: 1}}); err != nil {
		t.Fatal(err)
	}
	var s store.Store = filestore.New(path)
	r, err := s.Lookup(context.Background(), "a")
	if err != nil || r.Name != "Apple" {
		t.Fatalf("Lookup = %+v, %v", r, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Lookup(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Errorf("Lookup with a cancelled context: err = %v, want context.Canceled", err)
	}
	// The context is checked before the file is read.
	missing := filestore.New(filepath.Join(t.TempDir(), "nope.tsv"))
	if _, err := missing.Lookup(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Errorf("Lookup of a missing file with a cancelled context: err = %v, want context.Canceled", err)
	}
	dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer dcancel()
	if _, err := s.Lookup(dctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Lookup past the deadline: err = %v, want context.DeadlineExceeded", err)
	}
}
