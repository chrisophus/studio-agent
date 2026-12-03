package tax

import "testing"

func TestLookup(t *testing.T) {
	for cc, want := range map[string]int{"DE": 1900, "BE": 2100, "FI": 2550, "LU": 1700} {
		r, ok := Lookup(cc)
		if !ok || r.BasisPoints != want {
			t.Errorf("Lookup(%q) = %v, %v, want %d", cc, r, ok, want)
		}
	}
	if _, ok := Lookup("US"); ok {
		t.Error("Lookup(US) found a rate")
	}
}

func TestStandardMatchesLookup(t *testing.T) {
	rates := Standard()
	if len(rates) < 10 {
		t.Fatalf("only %d standard rates", len(rates))
	}
	for cc, r := range rates {
		if got, _ := Lookup(cc); got != r {
			t.Errorf("Lookup(%q) = %v, Standard has %v", cc, got, r)
		}
	}
}

func TestPercentAndOf(t *testing.T) {
	r := Rate{BasisPoints: 2550}
	if got := r.Percent(); got != "25.50%" {
		t.Errorf("Percent = %q", got)
	}
	if got := r.Of(10000); got != 2550 {
		t.Errorf("Of(100.00) = %v", got)
	}
}
