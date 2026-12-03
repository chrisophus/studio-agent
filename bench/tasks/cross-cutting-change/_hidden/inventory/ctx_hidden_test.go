package inventory_test

import (
	"context"
	"reflect"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/inventory"
	"example.com/catalog/pricing"
)

func TestHiddenInventoryContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	for name, f := range map[string]func(s *ctxprobe.Store) error{
		"InStock": func(s *ctxprobe.Store) error {
			_, err := inventory.InStock(ctx, s, "pad", 5)
			return err
		},
		"Shortfall": func(s *ctxprobe.Store) error {
			short, err := inventory.Shortfall(ctx, s, []pricing.Line{{Key: "pen", Qty: 1}, {Key: "ink", Qty: 1}})
			if err == nil && !reflect.DeepEqual(short, []string{"ink"}) {
				t.Errorf("Shortfall = %v", short)
			}
			return err
		},
		"CheckAll": func(s *ctxprobe.Store) error {
			got, err := inventory.CheckAll(ctx, s, []string{"pen", "pad", "ink", "nib"})
			if err == nil && len(got) != 4 {
				t.Errorf("CheckAll = %v", got)
			}
			return err
		},
		"LowStock": func(s *ctxprobe.Store) error {
			low, err := inventory.LowStock(ctx, s, []string{"pen", "pad", "ink", "nib"}, 10)
			if err == nil && !reflect.DeepEqual(low, []string{"ink", "nib", "pad"}) {
				t.Errorf("LowStock = %v", low)
			}
			return err
		},
	} {
		s := ctxprobe.Default()
		if err := f(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		s.Check(t, "inventory."+name)
	}
}
