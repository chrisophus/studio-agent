package pricing_test

import (
	"context"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/pricing"
)

func TestHiddenPricingContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	s := ctxprobe.Default()
	if p, err := pricing.Quote(ctx, s, "pen", 10); err != nil || p != 1350 {
		t.Errorf("Quote = %d, %v", p, err)
	}
	if p, err := pricing.Total(ctx, s, []pricing.Line{{Key: "pen", Qty: 2}, {Key: "pad", Qty: 1}}); err != nil || p != 500 {
		t.Errorf("Total = %d, %v", p, err)
	}
	if r, err := pricing.Cheapest(ctx, s, []string{"pen", "nib", "cap"}); err != nil || r.Key != "nib" {
		t.Errorf("Cheapest = %+v, %v", r, err)
	}
	if d, err := pricing.Difference(ctx, s, "pen", "ink"); err != nil || d != 60 {
		t.Errorf("Difference = %d, %v", d, err)
	}
	if got := pricing.Discounted(100, 10); got != 900 {
		t.Errorf("Discounted = %d", got)
	}
	s.Check(t, "pricing")
}
