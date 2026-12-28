package agent

import (
	"bytes"
	"encoding/json"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// canonicalJSON returns a form of one JSON value that is the same for any two
// spellings of it: string escapes (Go writes "\u003c" where Python writes
// "<", Python writes "\u00e9" where Go writes "é"), white space and key order
// do not matter. Numbers are compared by value without going through
// float64. Text that is not valid JSON stands for itself.
func canonicalJSON(m json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(m))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return "!" + string(m)
	}
	var b bytes.Buffer
	writeCanonical(&b, v)
	return b.String()
}

// sameJSON says whether a and b are the same JSON value.
func sameJSON(a, b json.RawMessage) bool {
	return canonicalJSON(a) == canonicalJSON(b)
}

func writeCanonical(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Quote(k))
			b.WriteByte(':')
			writeCanonical(b, x[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonical(b, e)
		}
		b.WriteByte(']')
	case string:
		b.WriteString(strconv.Quote(x))
	case json.Number:
		b.WriteString(canonicalNumber(x))
	default: // true, false, null
		j, _ := json.Marshal(x)
		b.Write(j)
	}
}

// canonicalNumber writes a number as an exact fraction, so 1, 1.0 and 1e0 are
// one value and a long integer keeps every digit. A number too long to expand
// safely stands for its own text.
func canonicalNumber(n json.Number) string {
	s := n.String()
	if len(s) > 64 {
		return s
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 && len(s)-i > 5 {
		return s // an exponent that large would expand to a huge number
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return s
	}
	return r.RatString()
}
