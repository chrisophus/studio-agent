package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ledger(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut strings.Builder
	code := run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

// rows maps the first word of each line to the rest of its words.
func rows(out string) map[string][]string {
	m := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			m[f[0]] = f[1:]
		}
	}
	return m
}

func TestBalanceExample(t *testing.T) {
	out, errOut, code := ledger(t, "balance", "../../examples/march.journal")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	r := rows(out)
	for name, want := range map[string]string{
		"assets":   "9 4,095.30",
		"checking": "7 3,952.10",
		"food":     "3 118.30",
		"rent":     "1 900.00",
		"income":   "1 -2,850.00",
		"total":    "17 0.00",
	} {
		if got := strings.Join(r[name], " "); got != want {
			t.Errorf("%s row = %q, want %q\n%s", name, got, want, out)
		}
	}
}

func TestBalanceDepthAndDates(t *testing.T) {
	out, _, code := ledger(t, "balance", "-depth", "1", "-begin", "2024-03-02", "-end", "2024-03-09", "../../examples/march.journal")
	if code != 0 {
		t.Fatal(out)
	}
	r := rows(out)
	if got := strings.Join(r["expenses"], " "); got != "2 48.90" {
		t.Errorf("expenses row = %q\n%s", got, out)
	}
	if _, ok := r["food"]; ok {
		t.Errorf("-depth 1 shows sub-accounts:\n%s", out)
	}
}

func TestRegister(t *testing.T) {
	out, _, code := ledger(t, "register", "-account", "assets:cash", "../../examples/march.journal")
	if code != 0 {
		t.Fatal(out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[2], "-6.80  143.20") {
		t.Errorf("register:\n%s", out)
	}
}

func TestErrors(t *testing.T) {
	if _, _, code := ledger(t); code != 2 {
		t.Errorf("no arguments: exit %d, want 2", code)
	}
	if _, _, code := ledger(t, "frobnicate", "x"); code != 2 {
		t.Errorf("unknown command: exit %d, want 2", code)
	}
	bad := filepath.Join(t.TempDir(), "bad.journal")
	if err := os.WriteFile(bad, []byte("2024-03-01 Shop\n    a  1.00\n    b  2.00\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := ledger(t, "balance", bad)
	if code != 1 || !strings.Contains(errOut, "bad.journal: line 1: transaction does not balance: off by 3.00") {
		t.Errorf("unbalanced journal: exit %d, %q", code, errOut)
	}
}
