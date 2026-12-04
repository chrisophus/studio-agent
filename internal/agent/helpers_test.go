package agent

import "testing"

func TestCheckSubTier(t *testing.T) {
	for _, c := range []struct {
		tier, why string
		fails     bool
	}{
		{"", "", false},
		{"medium", "", false},
		{"cheap", "", false},
		{"strong", "", true},
		{"strong", "  ", true},
		{"Strong", "", true},
		{"auto", "", true},
		{"AUTO", "", true},
		{"strong", "needs deep reasoning", false},
		{"auto", "needs deep reasoning", false},
	} {
		err := CheckSubTier(c.tier, c.why)
		if (err != nil) != c.fails {
			t.Errorf("CheckSubTier(%q, %q) = %v, want failure %v", c.tier, c.why, err, c.fails)
		}
	}
}
