// Package money handles amounts of euro cents.
package money

import (
	"fmt"
	"strconv"
	"strings"
)

// Cents is an amount in euro cents.
type Cents int64

// String formats c as euros with two decimals, like "-12.05".
func (c Cents) String() string {
	sign := ""
	v := int64(c)
	if v < 0 {
		sign, v = "-", -v
	}
	return fmt.Sprintf("%s%d.%02d", sign, v/100, v%100)
}

// Parse reads an amount written as euros, with up to two decimals.
func Parse(s string) (Cents, error) {
	orig := s
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, dot := strings.Cut(s, ".")
	if whole == "" || (dot && (frac == "" || len(frac) > 2)) {
		return 0, fmt.Errorf("money: bad amount %q", orig)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w < 0 {
		return 0, fmt.Errorf("money: bad amount %q", orig)
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("money: bad amount %q", orig)
	}
	v := Cents(w*100 + f)
	if neg {
		v = -v
	}
	return v, nil
}

// Share is bp basis points (hundredths of a percent) of c, rounded half
// away from zero.
func Share(c Cents, bp int) Cents {
	v := int64(c) * int64(bp)
	q, r := v/10000, v%10000
	switch {
	case r*2 >= 10000:
		q++
	case r*2 <= -10000:
		q--
	}
	return Cents(q)
}
