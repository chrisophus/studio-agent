// Package report builds the reports the command prints.
package report

import (
	"io"
	"strconv"

	"example.com/ledger/internal/balance"
	"example.com/ledger/internal/format"
	"example.com/ledger/internal/model"
)

// BalanceOptions shape the balance report.
type BalanceOptions struct {
	// Depth limits how many account levels are shown; 0 shows all.
	Depth int
	Range balance.Range
}

// Balance writes the balance report: every account with its number of
// postings and its balance, sub-accounts indented under their parents, then
// the grand total.
func Balance(w io.Writer, txns []model.Transaction, opt BalanceOptions) error {
	txns = balance.Filter(txns, opt.Range)
	roots := balance.Tree(balance.Sum(txns))
	t := format.NewTable(
		format.Column{Title: "ACCOUNT"},
		format.Column{Title: "POSTINGS", Align: format.Right},
		format.Column{Title: "BALANCE", Align: format.Right},
	)
	for _, n := range balance.Flatten(roots, opt.Depth) {
		t.Row(format.Indent(n.Name, n.Depth), strconv.Itoa(n.Postings), format.Money(n.Amount))
	}
	var postings int
	var total model.Amount
	for _, n := range roots {
		postings += n.Postings
		total += n.Amount
	}
	t.Rule()
	t.Row("total", strconv.Itoa(postings), format.Money(total))
	return t.Write(w)
}
