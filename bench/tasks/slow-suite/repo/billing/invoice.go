package billing

import (
	"fmt"
	"strings"

	"example.com/ledger/money"
	"example.com/ledger/tax"
)

// Customer is who an invoice is addressed to.
type Customer struct {
	ID      string
	Name    string
	Country string
	// Business customers with a VAT ID abroad are reverse charged.
	Business bool
	VATID    string
}

// Product is something we sell.
type Product struct {
	SKU  string
	Name string
	Unit money.Cents
}

// Line is a quantity of one product.
type Line struct {
	Product Product
	Qty     int
}

// Amount is the line's price before discount and tax.
func (l Line) Amount() money.Cents {
	return l.Product.Unit * money.Cents(l.Qty)
}

// Invoice is a priced, numbered invoice or credit note.
type Invoice struct {
	Number   string
	Ref      string // for a credit note, the invoice it cancels
	Customer Customer
	Lines    []Line
	Rate     tax.Rate

	Subtotal      money.Cents
	Discount      money.Cents
	Tax           money.Cents
	Total         money.Cents
	ReverseCharge bool
	Notes         []string
}

// Net is the subtotal less the discount.
func (inv Invoice) Net() money.Cents {
	return inv.Subtotal - inv.Discount
}

// IsCredit reports whether inv is a credit note.
func (inv Invoice) IsCredit() bool {
	return inv.Ref != ""
}

// Render lays the invoice out as plain text.
func Render(inv Invoice) string {
	var b strings.Builder
	kind := "Invoice"
	if inv.IsCredit() {
		kind = "Credit note"
	}
	fmt.Fprintf(&b, "%s %s\n", kind, inv.Number)
	fmt.Fprintf(&b, "Bill to: %s (%s)\n", inv.Customer.Name, inv.Customer.Country)
	for _, l := range inv.Lines {
		fmt.Fprintf(&b, "  %4d x %-20s @ %9s = %10s\n", l.Qty, l.Product.Name, l.Product.Unit, l.Amount())
	}
	row := func(label string, c money.Cents) {
		fmt.Fprintf(&b, "%-30s %18s\n", label, c)
	}
	row("Subtotal", inv.Subtotal)
	if inv.Discount != 0 {
		row("Volume discount", -inv.Discount)
	}
	if inv.ReverseCharge {
		row("VAT (reverse charge)", 0)
	} else {
		row("VAT "+inv.Rate.Percent(), inv.Tax)
	}
	row("Total", inv.Total)
	for _, n := range inv.Notes {
		fmt.Fprintf(&b, "Note: %s\n", n)
	}
	return b.String()
}
