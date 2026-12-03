package format

import (
	"strings"
	"time"
)

// Indent puts two spaces per level of depth before s, for account trees.
func Indent(s string, depth int) string {
	return strings.Repeat("  ", depth) + s
}

// Truncate shortens s to at most n characters, ending it with "…" when
// something was cut.
func Truncate(s string, n int) string {
	if Width(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// Date writes a date the way reports show it.
func Date(d time.Time) string {
	return d.Format("2006-01-02")
}
