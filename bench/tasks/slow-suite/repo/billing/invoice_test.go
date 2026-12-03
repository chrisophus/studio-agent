package billing

import (
	"strings"
	"testing"
)

func TestInvoiceGermanConsumer(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "mueller-de"), f.line(t, "ledger-pro", 2))
	wantAmounts(t, inv, "18.62", "116.62")
}

func TestInvoiceGermanBusiness(t *testing.T) {
	f := loadFixture(t)
	// A business in the seller's own country pays VAT as usual.
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "acme-de"), f.line(t, "audit-pack", 1))
	if inv.ReverseCharge {
		t.Error("domestic business invoice is reverse charged")
	}
	wantAmounts(t, inv, "22.80", "142.80")
}

func TestInvoiceDutchBusiness(t *testing.T) {
	f := loadFixture(t)
	c := f.customer(t, "bakker-nl")
	inv := mustInvoice(t, NewEngine(Options{}), c, f.line(t, "onboarding", 1), f.line(t, "seat", 5))
	if !inv.ReverseCharge {
		t.Error("EU business invoice is not reverse charged")
	}
	wantAmounts(t, inv, "0.00", "510.00")
	if len(inv.Notes) != 1 || !strings.Contains(inv.Notes[0], c.VATID) {
		t.Errorf("notes %q do not name the VAT ID", inv.Notes)
	}
}

func TestInvoiceFrenchConsumer(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "dupont-fr"), f.line(t, "onboarding", 1))
	wantAmounts(t, inv, "90.00", "540.00")
}

func TestInvoiceIrishConsumer(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "murphy-ie"), f.line(t, "ledger-pro", 1))
	wantAmounts(t, inv, "11.27", "60.27")
}

func TestInvoiceBelgianConsumer(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "peeters-be"), f.line(t, "audit-pack", 1))
	wantAmounts(t, inv, "25.20", "145.20")
}

func TestInvoiceItalianConsumer(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "rossi-it"), f.line(t, "seat", 3))
	wantAmounts(t, inv, "7.92", "43.92")
}

func TestInvoiceSpanishMultipleLines(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "garcia-es"),
		f.line(t, "ledger-pro", 1), f.line(t, "seat", 2), f.line(t, "audit-pack", 1))
	if inv.Subtotal.String() != "193.00" {
		t.Errorf("subtotal = %s, want 193.00", inv.Subtotal)
	}
	wantAmounts(t, inv, "40.53", "233.53")
}

func TestInvoiceRounding(t *testing.T) {
	f := loadFixture(t)
	// 25.5% of 49.00 is 12.495: half a cent rounds up.
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "virtanen-fi"), f.line(t, "ledger-pro", 1))
	wantAmounts(t, inv, "12.50", "61.50")
}
