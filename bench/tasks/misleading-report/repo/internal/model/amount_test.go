package model

import "testing"

func TestParseAmount(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Amount
	}{
		{"42.10", 4210},
		{"-900", -90000},
		{"1,234.5", 123450},
		{"$12", 1200},
		{"-$3.00", -300},
		{"$-3.07", -307},
		{"0.05", 5},
		{".5", 50},
	} {
		got, err := ParseAmount(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseAmount(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "-", "1.234", "12.", "abc", "1.2x", "$"} {
		if _, err := ParseAmount(bad); err == nil {
			t.Errorf("ParseAmount(%q) did not fail", bad)
		}
	}
}

func TestAmountString(t *testing.T) {
	for a, want := range map[Amount]string{0: "0.00", 5: "0.05", -123450: "-1234.50", 100: "1.00"} {
		if got := a.String(); got != want {
			t.Errorf("Amount(%d).String() = %q, want %q", int64(a), got, want)
		}
	}
}

func TestComplete(t *testing.T) {
	tx := Transaction{Line: 1, Postings: []Posting{
		{Account: "expenses:food", Amount: 4210, Line: 2},
		{Account: "expenses:drink", Amount: 300, Line: 3},
		{Account: "assets:cash", Elided: true, Line: 4},
	}}
	if err := tx.Complete(); err != nil {
		t.Fatal(err)
	}
	if got := tx.Postings[2].Amount; got != -4510 {
		t.Errorf("elided amount = %d, want -4510", got)
	}
	bad := Transaction{Line: 7, Postings: []Posting{{Amount: 100}, {Amount: -90}}}
	if err := bad.Complete(); err == nil || err.Error() != "transaction does not balance: off by 0.10" {
		t.Errorf("unbalanced: %v", err)
	}
	two := Transaction{Line: 1, Postings: []Posting{{Elided: true, Line: 2}, {Elided: true, Line: 3}}}
	if err := two.Complete(); err == nil {
		t.Error("two elided amounts were accepted")
	}
}
