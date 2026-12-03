package balance

import (
	"strings"
	"time"

	"example.com/ledger/internal/model"
)

// Entry is one line of the register: a posting and the running total of
// all the postings listed up to it.
type Entry struct {
	Date    time.Time
	Payee   string
	Account string
	Amount  model.Amount
	Running model.Amount
}

// Register lists the postings of txns in journal order, keeping only those
// to account or to accounts below it ("expenses" matches "expenses:food");
// an empty account keeps them all.
func Register(txns []model.Transaction, account string) []Entry {
	var out []Entry
	var running model.Amount
	for _, t := range txns {
		for _, p := range t.Postings {
			if !Matches(p.Account, account) {
				continue
			}
			running += p.Amount
			out = append(out, Entry{Date: t.Date, Payee: t.Payee, Account: p.Account, Amount: p.Amount, Running: running})
		}
	}
	return out
}

// Matches reports whether account is want or one of its sub-accounts.
func Matches(account, want string) bool {
	return want == "" || account == want || strings.HasPrefix(account, want+":")
}
