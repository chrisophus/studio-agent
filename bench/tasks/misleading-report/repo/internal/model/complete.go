package model

import "fmt"

// Complete fills in the amount of the one posting that left it out, so that
// the postings add up to zero, and reports a transaction that cannot
// balance.
func (t *Transaction) Complete() error {
	if len(t.Postings) < 2 {
		return fmt.Errorf("transaction has %d posting(s), want at least 2", len(t.Postings))
	}
	var sum Amount
	elided := -1
	for i, p := range t.Postings {
		if !p.Elided {
			sum += p.Amount
			continue
		}
		if elided >= 0 {
			return fmt.Errorf("transaction leaves out more than one amount (lines %d and %d)", t.Postings[elided].Line, p.Line)
		}
		elided = i
	}
	if elided >= 0 {
		t.Postings[elided].Amount = -sum
		return nil
	}
	if sum != 0 {
		return fmt.Errorf("transaction does not balance: off by %s", sum)
	}
	return nil
}
