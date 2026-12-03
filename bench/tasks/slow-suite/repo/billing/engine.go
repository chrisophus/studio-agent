// Package billing turns orders into invoices and credit notes.
package billing

import (
	"errors"
	"fmt"

	"example.com/ledger/money"
	"example.com/ledger/tax"
)

// VolumeThreshold is the net order value from which the volume discount
// applies, and VolumeDiscountBP the discount in basis points.
const (
	VolumeThreshold  money.Cents = 100000
	VolumeDiscountBP             = 500
)

// Options configure an Engine. The zero value is usable.
type Options struct {
	// Home is the seller's country; it defaults to "DE". Business
	// customers in other countries are invoiced without VAT (reverse
	// charge).
	Home string
	// Prefix starts every invoice number; it defaults to "INV".
	Prefix string
	// VolumeDiscount turns on the discount on large orders.
	VolumeDiscount bool
	// RateOverrides replace the standard VAT rate of some countries for
	// this engine, for special schemes such as reduced rates.
	RateOverrides map[string]tax.Rate
}

// Engine issues numbered invoices.
type Engine struct {
	opts  Options
	rates map[string]tax.Rate
	seq   int
}

// Errors returned by Invoice.
var (
	ErrNoLines        = errors.New("billing: invoice has no lines")
	ErrBadQuantity    = errors.New("billing: quantity must be positive")
	ErrUnknownCountry = errors.New("billing: no VAT rate for country")
)

// NewEngine makes an engine with the given options.
func NewEngine(opts Options) *Engine {
	if opts.Home == "" {
		opts.Home = "DE"
	}
	if opts.Prefix == "" {
		opts.Prefix = "INV"
	}
	rates := tax.Standard()
	for cc, r := range opts.RateOverrides {
		rates[cc] = r
	}
	return &Engine{opts: opts, rates: rates}
}

// Rate is the VAT rate the engine charges in a country.
func (e *Engine) Rate(country string) (tax.Rate, error) {
	r, ok := e.rates[country]
	if !ok {
		return tax.Rate{}, fmt.Errorf("%w %q", ErrUnknownCountry, country)
	}
	return r, nil
}

// Invoice prices the lines for customer c and gives the invoice the next
// number. A failed invoice does not use up a number.
func (e *Engine) Invoice(c Customer, lines []Line) (Invoice, error) {
	if len(lines) == 0 {
		return Invoice{}, ErrNoLines
	}
	rate, err := e.Rate(c.Country)
	if err != nil {
		return Invoice{}, err
	}
	inv := Invoice{Customer: c, Lines: append([]Line(nil), lines...), Rate: rate}
	for _, l := range lines {
		if l.Qty <= 0 {
			return Invoice{}, fmt.Errorf("%w: %s x %d", ErrBadQuantity, l.Product.SKU, l.Qty)
		}
		inv.Subtotal += l.Amount()
	}
	if e.opts.VolumeDiscount && inv.Subtotal >= VolumeThreshold {
		inv.Discount = money.Share(inv.Subtotal, VolumeDiscountBP)
	}
	net := inv.Net()
	if c.Business && c.VATID != "" && c.Country != e.opts.Home {
		inv.ReverseCharge = true
		inv.Notes = append(inv.Notes, "VAT reverse charged: the customer accounts for VAT ("+c.VATID+")")
	} else {
		inv.Tax = rate.Of(net)
	}
	inv.Total = net + inv.Tax
	e.seq++
	inv.Number = fmt.Sprintf("%s-%04d", e.opts.Prefix, e.seq)
	return inv, nil
}

// Credit is the credit note cancelling inv: the same lines and amounts,
// negated, referring to inv's number.
func (e *Engine) Credit(inv Invoice) Invoice {
	cn := inv
	cn.Number = "CN-" + inv.Number
	cn.Ref = inv.Number
	cn.Lines = make([]Line, len(inv.Lines))
	for i, l := range inv.Lines {
		l.Qty = -l.Qty
		cn.Lines[i] = l
	}
	cn.Subtotal, cn.Discount, cn.Tax, cn.Total = -inv.Subtotal, -inv.Discount, -inv.Tax, -inv.Total
	cn.Notes = append([]string{"Credit note for " + inv.Number}, inv.Notes...)
	return cn
}
