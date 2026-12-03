package journal

import (
	"fmt"
	"strings"

	"example.com/ledger/internal/model"
)

// parsePosting reads a posting line whose indentation has been removed:
//
//	expenses:eating out    42.10  ; lunch with Sam
//
// The account comes first and may contain single spaces. An optional amount
// and an optional comment follow it.
func parsePosting(s string) (model.Posting, error) {
	var p model.Posting
	end := accountEnd(s)
	p.Account = strings.TrimRight(s[:end], " ")
	if err := checkAccount(p.Account); err != nil {
		return p, err
	}
	rest := s[end:]
	if i := strings.IndexByte(rest, ';'); i >= 0 {
		p.Comment = strings.TrimSpace(rest[i+1:])
		rest = rest[:i]
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		p.Elided = true
		return p, nil
	}
	a, err := model.ParseAmount(rest)
	if err != nil {
		return p, err
	}
	p.Amount = a
	return p, nil
}

// accountEnd returns where the account name at the start of s ends: at the
// first tab, or at the first of two spaces in a row, whichever comes first.
// It returns len(s) when only the account is there.
func accountEnd(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i-1] == '\t' || s[i-1] == ' ' && s[i] == ' ' {
			return i
		}
	}
	return len(s)
}

// checkAccount rejects account names with an empty level ("expenses::food")
// or a comment sign in them.
func checkAccount(a string) error {
	if a == "" {
		return fmt.Errorf("posting has no account")
	}
	if strings.ContainsAny(a, ";#") {
		return fmt.Errorf("bad account name %q", a)
	}
	for _, level := range strings.Split(a, ":") {
		if level == "" {
			return fmt.Errorf("account %q has an empty level", a)
		}
	}
	return nil
}
