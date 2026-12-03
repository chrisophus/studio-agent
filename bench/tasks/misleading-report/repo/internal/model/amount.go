package model

import (
	"errors"
	"fmt"
	"strings"
)

// Amount is a sum of money in cents.
type Amount int64

// ParseAmount reads an amount as journals write it: "42.10", "-900",
// "1,234.5", "$12", "-$3.00" or "$-3.00". At most two decimals are allowed.
func ParseAmount(s string) (Amount, error) {
	orig := s
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	}
	s = strings.TrimPrefix(s, "$")
	if !neg && strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	whole = strings.ReplaceAll(whole, ",", "")
	if whole == "" && frac == "" {
		return 0, fmt.Errorf("bad amount %q", orig)
	}
	if len(frac) > 2 || (hasDot && frac == "") {
		return 0, fmt.Errorf("bad amount %q: want at most two decimals", orig)
	}
	var cents int64
	for _, c := range whole {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("bad amount %q", orig)
		}
		cents = cents*10 + int64(c-'0')
		if cents > 1e15 {
			return 0, errors.New("amount too large: " + orig)
		}
	}
	frac += strings.Repeat("0", 2-len(frac))
	for _, c := range frac {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("bad amount %q", orig)
		}
		cents = cents*10 + int64(c-'0')
	}
	if neg {
		cents = -cents
	}
	return Amount(cents), nil
}

// String writes a as plain decimal, "-1234.50"; package format has the
// version with thousands separators for reports.
func (a Amount) String() string {
	sign := ""
	if a < 0 {
		sign, a = "-", -a
	}
	return fmt.Sprintf("%s%d.%02d", sign, a/100, a%100)
}
