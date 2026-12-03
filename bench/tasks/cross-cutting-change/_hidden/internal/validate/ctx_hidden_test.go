package validate_test

import (
	"context"
	"errors"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/internal/validate"
	"example.com/catalog/pricing"
	"example.com/catalog/store"
)

func TestHiddenValidateContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	s := ctxprobe.Default()
	if err := validate.Key("pen"); err != nil {
		t.Error(err)
	}
	if err := validate.Lines(ctx, s, []pricing.Line{{Key: "pen", Qty: 1}, {Key: "pad", Qty: 2}}); err != nil {
		t.Errorf("Lines: %v", err)
	}
	if err := validate.Lines(ctx, s, []pricing.Line{{Key: "cap", Qty: 1}}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Lines with cap: err = %v", err)
	}
	if err := validate.PriceAtMost(ctx, s, "pad", 100); err == nil {
		t.Error("PriceAtMost(pad, 100) gave no error")
	}
	s.Check(t, "validate.Lines and validate.PriceAtMost")
}
