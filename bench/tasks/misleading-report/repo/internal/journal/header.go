package journal

import (
	"fmt"
	"strings"
	"time"

	"example.com/ledger/internal/model"
)

// dateLayouts are the date forms a header may start with.
var dateLayouts = []string{"2006-01-02", "2006/01/02"}

// parseHeader reads a transaction's first line:
//
//	2024-03-01 * (1042) Corner shop  ; weekly shop
//
// The status and the code are optional.
func parseHeader(s string) (model.Transaction, error) {
	var t model.Transaction
	date, rest, _ := strings.Cut(s, " ")
	d, err := parseDate(date)
	if err != nil {
		return t, err
	}
	t.Date = d
	rest = strings.TrimSpace(rest)
	if rest != "" && (rest[0] == '*' || rest[0] == '!') {
		t.Status = model.Status(rest[0])
		rest = strings.TrimSpace(rest[1:])
	}
	if strings.HasPrefix(rest, "(") {
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return t, fmt.Errorf("unclosed code in %q", s)
		}
		t.Code = rest[1:end]
		rest = strings.TrimSpace(rest[end+1:])
	}
	if i := strings.IndexByte(rest, ';'); i >= 0 {
		t.Comment = strings.TrimSpace(rest[i+1:])
		rest = strings.TrimSpace(rest[:i])
	}
	if rest == "" {
		return t, fmt.Errorf("transaction has no payee")
	}
	t.Payee = rest
	return t, nil
}

func parseDate(s string) (time.Time, error) {
	for _, layout := range dateLayouts {
		if d, err := time.Parse(layout, s); err == nil {
			return d, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad date %q: want YYYY-MM-DD", s)
}
