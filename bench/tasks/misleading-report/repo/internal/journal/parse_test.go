package journal

import (
	"errors"
	"strings"
	"testing"
	"time"

	"example.com/ledger/internal/model"
)

const sample = `; household journal
# second comment style

2024-03-01 * (1042) Corner shop  ; weekly shop
    expenses:food          42.10
    expenses:eating out     8.50  ; coffee
    assets:checking

2024/03/02 ! Landlord
    expenses:rent        $900.00
    assets:checking     -$900.00
`

func TestParse(t *testing.T) {
	txns, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 2 {
		t.Fatalf("got %d transactions, want 2", len(txns))
	}
	a, b := txns[0], txns[1]
	if want := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC); !a.Date.Equal(want) {
		t.Errorf("date = %v, want %v", a.Date, want)
	}
	if a.Status != model.Cleared || a.Code != "1042" || a.Payee != "Corner shop" || a.Comment != "weekly shop" || a.Line != 4 {
		t.Errorf("first header = %+v", a)
	}
	if b.Status != model.Pending || b.Payee != "Landlord" || b.Line != 9 {
		t.Errorf("second header = %+v", b)
	}
	if len(a.Postings) != 3 || len(b.Postings) != 2 {
		t.Fatalf("postings: %d and %d", len(a.Postings), len(b.Postings))
	}
	wantAmounts := []model.Amount{4210, 850, -5060}
	for i, p := range a.Postings {
		if p.Amount != wantAmounts[i] {
			t.Errorf("posting %d amount = %v, want %v", i, p.Amount, wantAmounts[i])
		}
	}
	if p := a.Postings[1]; p.Comment != "coffee" || p.Line != 6 {
		t.Errorf("second posting = %+v", p)
	}
	if p := a.Postings[2]; p.Account != "assets:checking" || !p.Elided {
		t.Errorf("elided posting = %+v", p)
	}
	if b.Postings[0].Amount != 90000 || b.Postings[1].Amount != -90000 {
		t.Errorf("rent amounts = %v, %v", b.Postings[0].Amount, b.Postings[1].Amount)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct {
		in   string
		line int
		msg  string
	}{
		{"    assets:cash  1.00\n", 1, "posting outside a transaction"},
		{"2024-13-01 Shop\n", 1, "bad date"},
		{"2024-03-01 Shop\n  a  1.00\n  b  -2.00\n", 1, "does not balance"},
		{"2024-03-01 Shop\n  a  1.00\n  b  1.2.3\n", 3, "bad amount"},
		{"2024-03-01 Shop\n  a::b  1.00\n  c\n", 2, "empty level"},
		{"2024-03-01 *\n  a  1.00\n  b\n", 1, "no payee"},
	} {
		_, err := Parse(strings.NewReader(tc.in))
		var e *Error
		if !errors.As(err, &e) || e.Line != tc.line || !strings.Contains(e.Msg, tc.msg) {
			t.Errorf("Parse(%q) = %v; want line %d: ...%s...", tc.in, err, tc.line, tc.msg)
		}
	}
}
