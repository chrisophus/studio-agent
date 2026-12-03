package money

import "testing"

func TestString(t *testing.T) {
	for c, want := range map[Cents]string{0: "0.00", 5: "0.05", 1234: "12.34", -1205: "-12.05", 100000: "1000.00"} {
		if got := c.String(); got != want {
			t.Errorf("Cents(%d).String() = %q, want %q", int64(c), got, want)
		}
	}
}

func TestParse(t *testing.T) {
	for s, want := range map[string]Cents{"0": 0, "12.34": 1234, "12.3": 1230, "-1.05": -105, "49": 4900} {
		got, err := Parse(s)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v, want %d", s, got, err, want)
		}
	}
	for _, s := range []string{"", "-", "1.", "1.234", "a.10", "1.-5", "--1"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) succeeded", s)
		}
	}
}

func TestShare(t *testing.T) {
	cases := []struct {
		c    Cents
		bp   int
		want Cents
	}{
		{10000, 1900, 1900},
		{9800, 1900, 1862},
		{50, 2100, 11},   // 10.5 rounds up
		{-50, 2100, -11}, // and away from zero
		{149, 500, 7},
		{0, 2500, 0},
	}
	for _, c := range cases {
		if got := Share(c.c, c.bp); got != c.want {
			t.Errorf("Share(%d, %d) = %d, want %d", c.c, c.bp, got, c.want)
		}
	}
}
