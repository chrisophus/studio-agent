package format

import (
	"strconv"

	"example.com/ledger/internal/model"
)

// Money writes an amount with two decimals and commas between thousands:
// "-1,234.50".
func Money(a model.Amount) string {
	neg := a < 0
	if neg {
		a = -a
	}
	whole := strconv.FormatInt(int64(a/100), 10)
	cents := int64(a % 100)
	var out []byte
	if neg {
		out = append(out, '-')
	}
	for i := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, whole[i])
	}
	out = append(out, '.', byte('0'+cents/10), byte('0'+cents%10))
	return string(out)
}
