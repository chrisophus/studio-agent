package cache_test

import (
	"context"
	"errors"
	"testing"

	"example.com/catalog/internal/cache"
	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/store"
)

func TestHiddenCacheContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	inner := ctxprobe.Default()
	var c store.Store = cache.New(inner)
	if err := c.(*cache.Cache).Warm(ctx, []string{"pen", "pad"}); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Lookup(ctx, "ink"); err != nil || r.Name != "Ink" {
		t.Fatalf("Lookup(ink) = %+v, %v", r, err)
	}
	if r, err := c.Lookup(ctx, "pen"); err != nil || r.Name != "Pen" {
		t.Fatalf("Lookup(pen) = %+v, %v", r, err)
	}
	inner.Check(t, "Cache.Warm and Cache.Lookup")
	if n := inner.Calls(); n != 3 {
		t.Errorf("the wrapped store was asked %d times, want 3", n)
	}
}

func TestHiddenCacheCancelled(t *testing.T) {
	inner := ctxprobe.Default()
	c := cache.New(inner)
	if _, err := c.Lookup(ctxprobe.With(context.Background()), "pen"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctxprobe.With(context.Background()))
	cancel()
	if _, err := c.Lookup(ctx, "pen"); !errors.Is(err, context.Canceled) {
		t.Errorf("cached key with a cancelled context: err = %v, want context.Canceled", err)
	}
	if _, err := c.Lookup(ctx, "pad"); !errors.Is(err, context.Canceled) {
		t.Errorf("uncached key with a cancelled context: err = %v, want context.Canceled", err)
	}
	if err := c.Warm(ctx, []string{"nib"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Warm with a cancelled context: err = %v, want context.Canceled", err)
	}
	if n := inner.Calls(); n != 1 {
		t.Errorf("the wrapped store was asked %d times, want 1 (not with a cancelled context)", n)
	}
}
