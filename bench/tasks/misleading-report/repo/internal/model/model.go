// Package model holds what a journal is made of: transactions, their
// postings and amounts of money.
package model

import "time"

// Status is the mark after a transaction's date.
type Status byte

// The statuses a transaction can have.
const (
	Unmarked Status = 0
	Pending  Status = '!'
	Cleared  Status = '*'
)

// Transaction is one dated entry in the journal.
type Transaction struct {
	Date   time.Time
	Status Status
	// Code is the optional text in parentheses before the payee.
	Code     string
	Payee    string
	Comment  string
	Postings []Posting
	// Line is the line of the transaction's header in the journal.
	Line int
}

// Posting moves an amount into (positive) or out of (negative) an account.
type Posting struct {
	// Account is the full account name, its levels separated by colons:
	// "expenses:food".
	Account string
	Amount  Amount
	// Elided is true when the journal left the amount out; Complete fills
	// it in.
	Elided  bool
	Comment string
	Line    int
}
