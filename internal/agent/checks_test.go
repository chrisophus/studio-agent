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
