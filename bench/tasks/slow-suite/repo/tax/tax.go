// Package tax knows the VAT rates of the countries we invoice.
package tax

import "example.com/ledger/money"

// Rate is a VAT rate.
type Rate struct {
	// BasisPoints is the rate in hundredths of a percent: 1900 is 19%.
	BasisPoints int
}

// Percent formats the rate like "19.00%".
func (r Rate) Percent() string {
	return money.Cents(r.BasisPoints).String() + "%"
}

// Of is the VAT at rate r on the net amount.
func (r Rate) Of(net money.Cents) money.Cents {
	return money.Share(net, r.BasisPoints)
}

// standard holds the standard VAT rate of each country we invoice, by ISO
// country code.
var standard = map[string]Rate{
	"AT": {2000},
	"BE": {2100},
	"DE": {1900},
	"DK": {2500},
	"ES": {2100},
	"FI": {2550},
	"FR": {2000},
	"IE": {2300},
	"IT": {2200},
	"LU": {1700},
	"NL": {2100},
	"PL": {2300},
	"PT": {2300},
	"SE": {2500},
}

// Standard returns the standard VAT rates by country code.
func Standard() map[string]Rate {
	return standard
}

// Lookup is the standard rate of one country.
func Lookup(country string) (Rate, bool) {
	r, ok := standard[country]
	return r, ok
}
