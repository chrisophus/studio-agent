package decide

import (
	"strings"
	"testing"
)

func TestFitNeverExceedsTheCap(t *testing.T) {
	qs := []Question{{Name: "a", Ask: strings.Repeat("q", 2000)}}
	for _, n := range []int{0, 100, 90_000, 500_000} {
		for _, h := range []int{10, 5000, 200_000} {
			out := Fit(strings.Repeat("h", h), strings.Repeat("line\n", n/5), qs)
			if got := (len(out) + 2064 + BytesPerToken - 1) / BytesPerToken; got > MaxInputTokens {
				t.Errorf("head %d body %d: ~%d tokens, over %d", h, n, got, MaxInputTokens)
			}
		}
	}
}

func TestFitKeepsTheNewestPart(t *testing.T) {
	body := strings.Repeat("old line\n", 20_000) + "NEWEST\n"
	out := Fit("head\n", body, nil)
	if !strings.HasPrefix(out, "head\n[the earlier part is left out]") || !strings.HasSuffix(out, "NEWEST\n") {
		t.Errorf("unexpected: %.60q … %.20q", out, out[len(out)-20:])
	}
	if short := Fit("h", "short", nil); short != "hshort" {
		t.Errorf("short input changed: %q", short)
	}
}

func TestCapTextKeepsBothEnds(t *testing.T) {
	qs := []Question{{Name: "a", Ask: "q"}}
	out := capText("START"+strings.Repeat("x", 500_000)+"END", qs)
	if len(out) > InputBytes(qs) || !strings.HasPrefix(out, "START") || !strings.HasSuffix(out, "END") {
		t.Errorf("len %d, %.10q … %.5q", len(out), out, out[len(out)-5:])
	}
}
