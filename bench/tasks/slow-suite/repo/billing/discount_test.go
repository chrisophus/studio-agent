package billing

import "testing"

func TestVolumeDiscountApplied(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{VolumeDiscount: true}), f.customer(t, "dupont-fr"), f.line(t, "onboarding", 3))
	if inv.Discount.String() != "67.50" {
		t.Errorf("discount = %s, want 67.50", inv.Discount)
	}
	wantAmounts(t, inv, "256.50", "1539.00")
}

func TestVolumeDiscountThreshold(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{VolumeDiscount: true})
	c := f.customer(t, "mueller-de")
	l := f.line(t, "seat", 2)
	l.Product.Unit = 50000
	if inv := mustInvoice(t, e, c, l); inv.Discount.String() != "50.00" {
		t.Errorf("discount at the threshold = %s, want 50.00", inv.Discount)
	}
	l.Qty, l.Product.Unit = 1, 99999
	if inv := mustInvoice(t, e, c, l); inv.Discount != 0 {
		t.Errorf("discount below the threshold = %s, want none", inv.Discount)
	}
}

func TestVolumeDiscountOff(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "dupont-fr"), f.line(t, "onboarding", 3))
	if inv.Discount != 0 {
		t.Errorf("discount = %s without VolumeDiscount", inv.Discount)
	}
	wantAmounts(t, inv, "270.00", "1620.00")
}

func TestDiscountBeforeTax(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{VolumeDiscount: true}), f.customer(t, "murphy-ie"), f.line(t, "onboarding", 4))
	if inv.Net().String() != "1710.00" {
		t.Errorf("net = %s, want 1710.00", inv.Net())
	}
	wantAmounts(t, inv, "393.30", "2103.30")
}

func TestReverseChargeWithDiscount(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{VolumeDiscount: true}), f.customer(t, "nowak-pl"), f.line(t, "onboarding", 3))
	if !inv.ReverseCharge {
		t.Error("not reverse charged")
	}
	wantAmounts(t, inv, "0.00", "1282.50")
}

func TestVolumeDiscountLuxembourg(t *testing.T) {
	f := loadFixture(t)
	// 17% of 1282.50 is 218.025: rounded up after the discount.
	inv := mustInvoice(t, NewEngine(Options{VolumeDiscount: true}), f.customer(t, "weber-lu"), f.line(t, "onboarding", 3))
	wantAmounts(t, inv, "218.03", "1500.53")
}
