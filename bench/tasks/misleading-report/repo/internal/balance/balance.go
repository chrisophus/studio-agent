// Package balance adds journal postings up: totals per account, the account
// tree with totals rolled up into parents, and the running register.
package balance

import (
	"sort"

	"example.com/ledger/internal/model"
)

// Total is what one account adds up to.
type Total struct {
	Account  string
	Postings int
	Amount   model.Amount
}

// Sum adds up the postings of txns per account. The totals are sorted by
// account name.
func Sum(txns []model.Transaction) []Total {
	byAccount := map[string]*Total{}
	for _, t := range txns {
		for _, p := range t.Postings {
			tot := byAccount[p.Account]
			if tot == nil {
				tot = &Total{Account: p.Account}
				byAccount[p.Account] = tot
			}
			tot.Postings++
			tot.Amount += p.Amount
		}
	}
	out := make([]Total, 0, len(byAccount))
	for _, tot := range byAccount {
		out = append(out, *tot)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Account < out[j].Account })
	return out
}
