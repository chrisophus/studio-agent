package balance

import (
	"time"

	"example.com/ledger/internal/model"
)

// Range is a span of dates: Begin is included, End is not. A zero Begin or
// End leaves that side open.
type Range struct {
	Begin, End time.Time
}

// Contains reports whether d falls in r.
func (r Range) Contains(d time.Time) bool {
	if !r.Begin.IsZero() && d.Before(r.Begin) {
		return false
	}
	if !r.End.IsZero() && !d.Before(r.End) {
		return false
	}
	return true
}

// Filter keeps the transactions dated in r.
func Filter(txns []model.Transaction, r Range) []model.Transaction {
	var out []model.Transaction
	for _, t := range txns {
		if r.Contains(t.Date) {
			out = append(out, t)
		}
	}
	return out
}
