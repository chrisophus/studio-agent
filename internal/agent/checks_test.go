package agent

import (
	"testing"
	"unicode/utf8"
)

func TestCutBytesKeepsCharactersWhole(t *testing.T) {
	for n := 0; n < 8; n++ {
		got := CutBytes("aé世b", n)
		if !utf8.ValidString(got) || len(got) > n {
			t.Errorf("CutBytes(%d) = %q", n, got)
		}
	}
	if CutBytes("abc", 5) != "abc" || CutBytes("aé", 2) != "a" {
		t.Error("CutBytes")
	}
}

func TestChecksLineOnlyShowsFlagged(t *testing.T) {
	none := []CheckAnswer{{Name: "tests_unverified", P: 0.4, Threshold: 0.7}, {Name: "asks_user", P: 0.01, Threshold: 0.8}}
	if got := ChecksLine(none); got != "" {
		t.Errorf("no check flagged, got %q", got)
	}
	one := append(none, CheckAnswer{Name: "partial_work", P: 0.9, Threshold: 0.8, Flagged: true})
	want := "[checks] partial_work 0.90 (flagged)"
	if got := ChecksLine(one); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
