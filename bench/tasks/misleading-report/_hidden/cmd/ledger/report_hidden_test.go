package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hiddenLedger(args ...string) (string, string, int) {
	var out, errOut strings.Builder
	code := run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

const hiddenApril = "2024-04-01 * Opening balance\n" +
	"    assets:checking   1,000.00\n" +
	"    assets:cash          80.00\n" +
	"    equity:opening\n" +
	"\n" +
	"2024-04-02 Market\n" +
	"\texpenses:food\t23.45\n" +
	"\tassets:cash\n" +
	"\n" +
	"2024-04-03 * Corner shop\n" +
	"    expenses:food         12.00\n" +
	"    expenses:household     7.99\n" +
	"    assets:checking\n" +
	"\n" +
	"2024-04-05 * Fuel\n" +
	"  expenses:car:fuel \t55.10\t; diesel\n" +
	"  assets:checking\t-55.10\n" +
	"\n" +
	"2024-04-07 Market\n" +
	"\texpenses:food\t\t8.20\n" +
	"\texpenses:car:parking  3.00\n" +
	"\tassets:cash\n"

func TestHiddenReports(t *testing.T) {
	april := filepath.Join(t.TempDir(), "april.journal")
	if err := os.WriteFile(april, []byte(hiddenApril), 0o644); err != nil {
		t.Fatal(err)
	}
	march := "../../examples/march.journal"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"balance", april}, "" +
			"ACCOUNT      POSTINGS    BALANCE\n" +
			"assets              6     970.26\n" +
			"  cash              3      45.35\n" +
			"  checking          3     924.91\n" +
			"equity              1  -1,080.00\n" +
			"  opening           1  -1,080.00\n" +
			"expenses            6     109.74\n" +
			"  car               2      58.10\n" +
			"    fuel            1      55.10\n" +
			"    parking         1       3.00\n" +
			"  food              3      43.65\n" +
			"  household         1       7.99\n" +
			"-----------  --------  ---------\n" +
			"total              13       0.00\n"},
		{[]string{"balance", "-depth", "1", april}, "" +
			"ACCOUNT   POSTINGS    BALANCE\n" +
			"assets           6     970.26\n" +
			"equity           1  -1,080.00\n" +
			"expenses         6     109.74\n" +
			"--------  --------  ---------\n" +
			"total           13       0.00\n"},
		{[]string{"register", "-account", "expenses:food", april}, "" +
			"DATE        PAYEE        ACCOUNT        AMOUNT  TOTAL\n" +
			"2024-04-02  Market       expenses:food   23.45  23.45\n" +
			"2024-04-03  Corner shop  expenses:food   12.00  35.45\n" +
			"2024-04-07  Market       expenses:food    8.20  43.65\n"},
		{[]string{"register", "-account", "expenses:car", "-begin", "2024-04-05", april}, "" +
			"DATE        PAYEE   ACCOUNT               AMOUNT  TOTAL\n" +
			"2024-04-05  Fuel    expenses:car:fuel      55.10  55.10\n" +
			"2024-04-07  Market  expenses:car:parking    3.00  58.10\n"},
		{[]string{"balance", march}, "" +
			"ACCOUNT     POSTINGS    BALANCE\n" +
			"assets             9   4,095.30\n" +
			"  cash             2     143.20\n" +
			"  checking         7   3,952.10\n" +
			"equity             1  -3,350.00\n" +
			"  opening          1  -3,350.00\n" +
			"expenses           6   2,104.70\n" +
			"  food             3     118.30\n" +
			"  rent             1     900.00\n" +
			"  travel           2   1,086.40\n" +
			"income             1  -2,850.00\n" +
			"  salary           1  -2,850.00\n" +
			"----------  --------  ---------\n" +
			"total             17       0.00\n"},
		{[]string{"register", "-account", "expenses:travel", march}, "" +
			"DATE        PAYEE         ACCOUNT          AMOUNT     TOTAL\n" +
			"2024-03-09  Rail tickets  expenses:travel  612.00    612.00\n" +
			"2024-03-15  City Hotel    expenses:travel  474.40  1,086.40\n"},
	} {
		out, errOut, code := hiddenLedger(tc.args...)
		if code != 0 {
			t.Errorf("ledger %q: exit %d: %s", tc.args, code, errOut)
			continue
		}
		if out != tc.want {
			t.Errorf("ledger %q printed:\n%s\nwant:\n%s", tc.args, out, tc.want)
		}
	}
}
