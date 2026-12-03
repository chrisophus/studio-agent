package store_test

import (
	"context"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/store"
)

func TestHiddenStoreContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	s := ctxprobe.Default()
	recs, err := store.LookupAll(ctx, s, []string{"pen", "ink"})
	if err != nil || len(recs) != 2 || recs[1].Name != "Ink" {
		t.Errorf("LookupAll = %+v, %v", recs, err)
	}
	if ok, err := store.Exists(ctx, s, "nib"); !ok || err != nil {
		t.Errorf("Exists(nib) = %v, %v", ok, err)
	}
	if ok, err := store.Exists(ctx, s, "cap"); ok || err != nil {
		t.Errorf("Exists(cap) = %v, %v", ok, err)
	}
	s.Check(t, "store.LookupAll and store.Exists")
}
