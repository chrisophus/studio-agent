package billing

import (
	"strings"
	"testing"

	"example.com/ledger/tax"
)

func wantLines(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("rendered invoice lacks %q:\n%s", w, out)
		}
	}
}

func TestRenderHeader(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "mueller-de"), f.line(t, "seat", 1))
	out := Render(inv)
	if !strings.HasPrefix(out, "Invoice INV-0001\nBill to: Jana Mueller (DE)\n") {
		t.Errorf("header:\n%s", out)
	}
}

func TestRenderLines(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{VolumeDiscount: true}), f.customer(t, "dupont-fr"),
		f.line(t, "ledger-pro", 2), f.line(t, "onboarding", 3))
	wantLines(t, Render(inv),
		"2 x Ledger Pro licence", "98.00",
		"3 x Onboarding day", "1350.00",
		"Volume discount", "-72.40",
		"VAT 20.00%", "275.12",
		"1650.72")
}

func TestRenderReverseCharge(t *testing.T) {
	f := loadFixture(t)
	inv := mustInvoice(t, NewEngine(Options{}), f.customer(t, "bakker-nl"), f.line(t, "seat", 1))
	out := Render(inv)
	wantLines(t, out, "VAT (reverse charge)", "Note: VAT reverse charged", "NL853746333B01")
	if strings.Contains(out, "21.00%") {
		t.Errorf("reverse charged invoice shows a rate:\n%s", out)
	}
}

func TestRenderReducedRate(t *testing.T) {
	f := loadFixture(t)
	// E-books sold to Belgian consumers are taxed at the reduced 6% rate.
	e := NewEngine(Options{RateOverrides: map[string]tax.Rate{"BE": {BasisPoints: 600}}})
	inv := mustInvoice(t, e, f.customer(t, "peeters-be"), f.line(t, "vat-guide", 2))
	wantLines(t, Render(inv), "2 x VAT guide (e-book)", "VAT 6.00%", "3.60", "63.60")
}

func TestRenderCreditNote(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	cn := e.Credit(mustInvoice(t, e, f.customer(t, "murphy-ie"), f.line(t, "seat", 2)))
	wantLines(t, Render(cn), "Credit note CN-INV-0001", "-2 x Extra seat", "-29.52", "Note: Credit note for INV-0001")
}
