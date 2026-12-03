package journal

import (
	"strings"
	"testing"

	"example.com/ledger/internal/model"
)

// TestHiddenPostingSeparators parses one posting written in many ways: the
// account ends at a tab or at two spaces, whatever blanks follow.
func TestHiddenPostingSeparators(t *testing.T) {
	for _, tc := range []struct {
		line    string
		account string
		amount  model.Amount
		elided  bool
		comment string
	}{
		{"expenses:food  42.10", "expenses:food", 4210, false, ""},
		{"expenses:food        42.10", "expenses:food", 4210, false, ""},
		{"expenses:food\t42.10", "expenses:food", 4210, false, ""},
		{"expenses:food\t\t42.10", "expenses:food", 4210, false, ""},
		{"expenses:food \t42.10", "expenses:food", 4210, false, ""},
		{"expenses:food\t   42.10", "expenses:food", 4210, false, ""},
		{"expenses:food\t-$1,042.10", "expenses:food", -104210, false, ""},
		{"expenses:eating out\t8.50  ; coffee", "expenses:eating out", 850, false, "coffee"},
		{"expenses:eating out   8.50\t; coffee", "expenses:eating out", 850, false, "coffee"},
		{"a b c\t1", "a b c", 100, false, ""},
		{"x\t2.5", "x", 250, false, ""},
		{"assets:checking\t; paid by card", "assets:checking", 0, true, "paid by card"},
		{"assets:checking  ; paid by card", "assets:checking", 0, true, "paid by card"},
		{"assets:checking", "assets:checking", 0, true, ""},
	} {
		other := "\tz"
		if tc.elided {
			other = "\tz\t1.00"
		}
		for _, indent := range []string{"    ", "\t", " \t "} {
			in := "2024-01-01 Test\n" + indent + tc.line + "\n" + other + "\n"
			txns, err := Parse(strings.NewReader(in))
			if err != nil {
				t.Errorf("Parse(%q): %v", in, err)
				continue
			}
			if len(txns) != 1 || len(txns[0].Postings) != 2 {
				t.Errorf("Parse(%q) = %+v", in, txns)
				continue
			}
			p := txns[0].Postings[0]
			if p.Account != tc.account {
				t.Errorf("Parse(%q): account = %q, want %q", in, p.Account, tc.account)
			}
			if p.Elided != tc.elided || p.Comment != tc.comment || (!tc.elided && p.Amount != tc.amount) {
				t.Errorf("Parse(%q): posting = %+v, want amount %d, elided %v, comment %q", in, p, tc.amount, tc.elided, tc.comment)
			}
			if z := txns[0].Postings[1]; z.Account != "z" {
				t.Errorf("Parse(%q): second account = %q, want %q", in, z.Account, "z")
			}
		}
	}
}

// TestHiddenMixedJournal checks that the same account written with tabs in
// one transaction and spaces in another is one account.
func TestHiddenMixedJournal(t *testing.T) {
	in := "2024-02-01 A\n" +
		"\texpenses:food\t10.00\n" +
		"\tassets:cash\n" +
		"\n" +
		"2024-02-02 B\n" +
		"    expenses:food    5.00\n" +
		"    assets:cash     -5.00\n" +
		"\n" +
		"2024-02-03 C\n" +
		"  expenses:food \t 2.50 ; snack\n" +
		"  assets:cash\t\t-2.50\n"
	txns, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 3 {
		t.Fatalf("got %d transactions, want 3", len(txns))
	}
	seen := map[string]model.Amount{}
	for _, tx := range txns {
		for _, p := range tx.Postings {
			seen[p.Account] += p.Amount
		}
	}
	want := map[string]model.Amount{"expenses:food": 1750, "assets:cash": -1750}
	if len(seen) != len(want) || seen["expenses:food"] != 1750 || seen["assets:cash"] != -1750 {
		t.Errorf("accounts = %v, want %v", seen, want)
	}
}
