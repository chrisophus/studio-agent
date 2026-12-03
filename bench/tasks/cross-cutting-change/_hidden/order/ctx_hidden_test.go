package order_test

import (
	"context"
	"reflect"
	"testing"

	"example.com/catalog/internal/ctxprobe"
	"example.com/catalog/order"
)

func TestHiddenOrderContext(t *testing.T) {
	ctx := ctxprobe.With(context.Background())
	s := ctxprobe.Default()
	b := order.NewBuilder(s)
	if err := b.Add(ctx, "pen", 10); err != nil {
		t.Fatal(err)
	}
	s.Check(t, "Builder.Add")

	// Place reaches the store through validate, inventory and pricing.
	s2 := ctxprobe.Default()
	b2 := order.NewBuilder(s2)
	if err := b2.Add(ctx, "nib", 2); err != nil {
		t.Fatal(err)
	}
	o, err := b2.Place(ctx)
	if err != nil || o.Total != 40 || len(b2.Lines()) != 1 {
		t.Fatalf("Place = %+v, %v", o, err)
	}
	s2.Check(t, "Builder.Place")

	s3 := ctxprobe.Default()
	desc, err := order.Describe(ctx, s3, o)
	if err != nil || !reflect.DeepEqual(desc, []string{"2 x Nib"}) {
		t.Errorf("Describe = %q, %v", desc, err)
	}
	s3.Check(t, "order.Describe")
}
