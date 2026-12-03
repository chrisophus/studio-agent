package billing

import (
	"sort"

	"example.com/ledger/money"
)

// Totals add up the invoices of one country.
type Totals struct {
	Count int
	Net   money.Cents
	Tax   money.Cents
	Gross money.Cents
}

// Summary is the totals by customer country.
type Summary map[string]Totals

// Summarize adds up invoices and credit notes by customer country.
func Summarize(invs []Invoice) Summary {
	s := Summary{}
	for _, inv := range invs {
		t := s[inv.Customer.Country]
		t.Count++
		t.Net += inv.Net()
		t.Tax += inv.Tax
		t.Gross += inv.Total
		s[inv.Customer.Country] = t
	}
	return s
}

// Countries are the summary's countries in order.
func (s Summary) Countries() []string {
	cc := make([]string, 0, len(s))
	for c := range s {
		cc = append(cc, c)
	}
	sort.Strings(cc)
	return cc
}

// Total adds up all countries.
func (s Summary) Total() Totals {
	var all Totals
	for _, t := range s {
		all.Count += t.Count
		all.Net += t.Net
		all.Tax += t.Tax
		all.Gross += t.Gross
	}
	return all
}
