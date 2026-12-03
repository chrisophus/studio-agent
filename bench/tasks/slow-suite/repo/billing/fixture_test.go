package billing

import (
	"testing"
	"time"
)

// fixtureLatency is how long the staging ledger store takes to hand out the
// test fixture. loadFixture waits for it so that the tests see the same
// timing as the integration environment.
const fixtureLatency = 3 * time.Second

// fixture is a snapshot of the customers and products in the staging ledger
// store.
type fixture struct {
	customers map[string]Customer
	products  map[string]Product
}

// loadFixture fetches a fresh snapshot of the staging data.
func loadFixture(t *testing.T) *fixture {
	t.Helper()
	time.Sleep(fixtureLatency)
	return &fixture{
		customers: map[string]Customer{
			"acme-de":      {ID: "acme-de", Name: "Acme GmbH", Country: "DE", Business: true, VATID: "DE811907980"},
			"mueller-de":   {ID: "mueller-de", Name: "Jana Mueller", Country: "DE"},
			"dupont-fr":    {ID: "dupont-fr", Name: "Luc Dupont", Country: "FR"},
			"bakker-nl":    {ID: "bakker-nl", Name: "Bakker Logistiek BV", Country: "NL", Business: true, VATID: "NL853746333B01"},
			"murphy-ie":    {ID: "murphy-ie", Name: "Aoife Murphy", Country: "IE"},
			"rossi-it":     {ID: "rossi-it", Name: "Marco Rossi", Country: "IT"},
			"garcia-es":    {ID: "garcia-es", Name: "Lucia Garcia", Country: "ES"},
			"peeters-be":   {ID: "peeters-be", Name: "Wim Peeters", Country: "BE"},
			"nowak-pl":     {ID: "nowak-pl", Name: "Nowak Sp. z o.o.", Country: "PL", Business: true, VATID: "PL5260250995"},
			"lindqvist-se": {ID: "lindqvist-se", Name: "Lindqvist AB", Country: "SE", Business: true},
			"virtanen-fi":  {ID: "virtanen-fi", Name: "Eero Virtanen", Country: "FI"},
			"weber-lu":     {ID: "weber-lu", Name: "Claire Weber", Country: "LU"},
		},
		products: map[string]Product{
			"ledger-pro": {SKU: "ledger-pro", Name: "Ledger Pro licence", Unit: 4900},
			"seat":       {SKU: "seat", Name: "Extra seat", Unit: 1200},
			"audit-pack": {SKU: "audit-pack", Name: "Audit pack", Unit: 12000},
			"onboarding": {SKU: "onboarding", Name: "Onboarding day", Unit: 45000},
			"vat-guide":  {SKU: "vat-guide", Name: "VAT guide (e-book)", Unit: 3000},
		},
	}
}

func (f *fixture) customer(t *testing.T, id string) Customer {
	t.Helper()
	c, ok := f.customers[id]
	if !ok {
		t.Fatalf("no customer %q in the fixture", id)
	}
	return c
}

// line is qty of the product with the given SKU.
func (f *fixture) line(t *testing.T, sku string, qty int) Line {
	t.Helper()
	p, ok := f.products[sku]
	if !ok {
		t.Fatalf("no product %q in the fixture", sku)
	}
	return Line{Product: p, Qty: qty}
}

// mustInvoice invoices the lines or fails the test.
func mustInvoice(t *testing.T, e *Engine, c Customer, lines ...Line) Invoice {
	t.Helper()
	inv, err := e.Invoice(c, lines)
	if err != nil {
		t.Fatalf("Invoice(%s): %v", c.ID, err)
	}
	return inv
}

// wantAmounts checks an invoice's tax and total.
func wantAmounts(t *testing.T, inv Invoice, tax, total string) {
	t.Helper()
	if got := inv.Tax.String(); got != tax {
		t.Errorf("%s: tax = %s, want %s", inv.Number, got, tax)
	}
	if got := inv.Total.String(); got != total {
		t.Errorf("%s: total = %s, want %s", inv.Number, got, total)
	}
}
