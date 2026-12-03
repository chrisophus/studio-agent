package billing

import (
	"errors"
	"testing"

	"example.com/ledger/tax"
)

func TestNewEngineDefaults(t *testing.T) {
	e := NewEngine(Options{})
	if e.opts.Home != "DE" || e.opts.Prefix != "INV" {
		t.Errorf("defaults: home %q, prefix %q", e.opts.Home, e.opts.Prefix)
	}
}

func TestInvoiceNumbering(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	c := f.customer(t, "mueller-de")
	first := mustInvoice(t, e, c, f.line(t, "seat", 1))
	second := mustInvoice(t, e, c, f.line(t, "seat", 2))
	if first.Number != "INV-0001" || second.Number != "INV-0002" {
		t.Errorf("numbers %q, %q", first.Number, second.Number)
	}
}

func TestInvoicePrefix(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{Prefix: "EU"})
	inv := mustInvoice(t, e, f.customer(t, "dupont-fr"), f.line(t, "seat", 1))
	if inv.Number != "EU-0001" {
		t.Errorf("number %q, want EU-0001", inv.Number)
	}
}

func TestFailedInvoiceKeepsNumber(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	c := f.customer(t, "rossi-it")
	if _, err := e.Invoice(c, []Line{f.line(t, "seat", 0)}); err == nil {
		t.Fatal("invoice with quantity 0 succeeded")
	}
	inv := mustInvoice(t, e, c, f.line(t, "seat", 1))
	if inv.Number != "INV-0001" {
		t.Errorf("number %q after a failed invoice, want INV-0001", inv.Number)
	}
}

func TestUnknownCountry(t *testing.T) {
	f := loadFixture(t)
	c := f.customer(t, "mueller-de")
	c.Country = "US"
	_, err := NewEngine(Options{}).Invoice(c, []Line{f.line(t, "seat", 1)})
	if !errors.Is(err, ErrUnknownCountry) {
		t.Errorf("err = %v, want ErrUnknownCountry", err)
	}
}

func TestEmptyInvoice(t *testing.T) {
	_, err := NewEngine(Options{}).Invoice(Customer{Country: "DE"}, nil)
	if !errors.Is(err, ErrNoLines) {
		t.Errorf("err = %v, want ErrNoLines", err)
	}
}

func TestNegativeQuantity(t *testing.T) {
	f := loadFixture(t)
	_, err := NewEngine(Options{}).Invoice(f.customer(t, "garcia-es"), []Line{f.line(t, "seat", 2), f.line(t, "audit-pack", -1)})
	if !errors.Is(err, ErrBadQuantity) {
		t.Errorf("err = %v, want ErrBadQuantity", err)
	}
}

func TestEngineRate(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	for _, id := range []string{"acme-de", "virtanen-fi", "murphy-ie"} {
		c := f.customer(t, id)
		r, err := e.Rate(c.Country)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"DE": 1900, "FI": 2550, "IE": 2300}[c.Country]
		if r.BasisPoints != want {
			t.Errorf("rate in %s = %d, want %d", c.Country, r.BasisPoints, want)
		}
	}
}

func TestRateOverride(t *testing.T) {
	f := loadFixture(t)
	// Luxembourg's temporary 16% rate.
	e := NewEngine(Options{RateOverrides: map[string]tax.Rate{"LU": {BasisPoints: 1600}}})
	inv := mustInvoice(t, e, f.customer(t, "weber-lu"), f.line(t, "seat", 10))
	wantAmounts(t, inv, "19.20", "139.20")
}
