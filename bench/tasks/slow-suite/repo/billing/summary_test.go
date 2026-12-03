package billing

import (
	"reflect"
	"testing"
)

func TestSummaryByCountry(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	invs := []Invoice{
		mustInvoice(t, e, f.customer(t, "mueller-de"), f.line(t, "ledger-pro", 2)),
		mustInvoice(t, e, f.customer(t, "acme-de"), f.line(t, "audit-pack", 1)),
		mustInvoice(t, e, f.customer(t, "dupont-fr"), f.line(t, "onboarding", 1)),
	}
	s := Summarize(invs)
	if got := s.Countries(); !reflect.DeepEqual(got, []string{"DE", "FR"}) {
		t.Fatalf("countries %v", got)
	}
	de := s["DE"]
	if de.Count != 2 || de.Net.String() != "218.00" || de.Tax.String() != "41.42" || de.Gross.String() != "259.42" {
		t.Errorf("DE totals %+v", de)
	}
	if all := s.Total(); all.Count != 3 || all.Gross.String() != "799.42" {
		t.Errorf("all totals %+v", all)
	}
}

func TestSummaryIncludesCredits(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{VolumeDiscount: true})
	inv := mustInvoice(t, e, f.customer(t, "virtanen-fi"), f.line(t, "onboarding", 3))
	s := Summarize([]Invoice{inv, e.Credit(inv)})
	if fi := s["FI"]; fi.Count != 2 || fi.Net != 0 || fi.Tax != 0 || fi.Gross != 0 {
		t.Errorf("FI totals %+v, want everything cancelled", fi)
	}
}

func TestSummaryEmpty(t *testing.T) {
	s := Summarize(nil)
	if len(s.Countries()) != 0 || s.Total() != (Totals{}) {
		t.Errorf("empty summary %+v", s)
	}
}
