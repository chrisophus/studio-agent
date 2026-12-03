package format

import (
	"strings"
	"testing"
	"time"

	"example.com/ledger/internal/model"
)

func TestTable(t *testing.T) {
	tb := NewTable(Column{Title: "ACCOUNT"}, Column{Title: "N", Align: Right}, Column{Title: "BALANCE", Align: Right})
	tb.Row("assets", "2", "-1,000.00")
	tb.Row(Indent("cash", 1), "2", "-1,000.00")
	tb.Row("équipe", "10", "5.00")
	tb.Rule()
	tb.Row("total", "12")
	var b strings.Builder
	if err := tb.Write(&b); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"ACCOUNT   N    BALANCE\n" +
		"assets    2  -1,000.00\n" +
		"  cash    2  -1,000.00\n" +
		"équipe   10       5.00\n" +
		"-------  --  ---------\n" +
		"total    12\n"
	if b.String() != want {
		t.Errorf("table:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestMoney(t *testing.T) {
	for a, want := range map[model.Amount]string{
		0:          "0.00",
		5:          "0.05",
		-99:        "-0.99",
		123456:     "1,234.56",
		-123456789: "-1,234,567.89",
		10000000:   "100,000.00",
	} {
		if got := Money(a); got != want {
			t.Errorf("Money(%d) = %q, want %q", int64(a), got, want)
		}
	}
}

func TestText(t *testing.T) {
	if got := Truncate("Corner shop and bakery", 10); got != "Corner sh…" {
		t.Errorf("Truncate = %q", got)
	}
	if got := Truncate("Shop", 10); got != "Shop" {
		t.Errorf("Truncate short = %q", got)
	}
	if got := Date(time.Date(2024, 3, 9, 0, 0, 0, 0, time.UTC)); got != "2024-03-09" {
		t.Errorf("Date = %q", got)
	}
}
