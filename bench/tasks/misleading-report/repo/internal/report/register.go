package report

import (
	"io"

	"example.com/ledger/internal/balance"
	"example.com/ledger/internal/format"
	"example.com/ledger/internal/model"
)

// PayeeWidth is the most characters of a payee the register shows.
const PayeeWidth = 20

// RegisterOptions shape the register report.
type RegisterOptions struct {
	// Account keeps only postings to this account and those below it.
	Account string
	Range   balance.Range
}

// Register writes the register report: one line per posting, with the
// running total.
func Register(w io.Writer, txns []model.Transaction, opt RegisterOptions) error {
	txns = balance.Filter(txns, opt.Range)
	t := format.NewTable(
		format.Column{Title: "DATE"},
		format.Column{Title: "PAYEE"},
		format.Column{Title: "ACCOUNT"},
		format.Column{Title: "AMOUNT", Align: format.Right},
		format.Column{Title: "TOTAL", Align: format.Right},
	)
	for _, e := range balance.Register(txns, opt.Account) {
		t.Row(format.Date(e.Date), format.Truncate(e.Payee, PayeeWidth), e.Account, format.Money(e.Amount), format.Money(e.Running))
	}
	return t.Write(w)
}
