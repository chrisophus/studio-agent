package billing

import "testing"

func TestCreditNoteNegates(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	inv := mustInvoice(t, e, f.customer(t, "rossi-it"), f.line(t, "seat", 3), f.line(t, "ledger-pro", 1))
	cn := e.Credit(inv)
	if cn.Subtotal != -inv.Subtotal || cn.Tax != -inv.Tax || cn.Total != -inv.Total {
		t.Errorf("credit note %v / %v / %v does not negate %v / %v / %v", cn.Subtotal, cn.Tax, cn.Total, inv.Subtotal, inv.Tax, inv.Total)
	}
	for i, l := range cn.Lines {
		if l.Qty != -inv.Lines[i].Qty {
			t.Errorf("line %d: qty %d", i, l.Qty)
		}
	}
	if inv.Lines[0].Qty != 3 {
		t.Errorf("crediting changed the invoice: qty %d", inv.Lines[0].Qty)
	}
}

func TestCreditNoteNumber(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	inv := mustInvoice(t, e, f.customer(t, "garcia-es"), f.line(t, "seat", 1))
	cn := e.Credit(inv)
	if cn.Number != "CN-INV-0001" || cn.Ref != "INV-0001" || !cn.IsCredit() || inv.IsCredit() {
		t.Errorf("credit note %q ref %q", cn.Number, cn.Ref)
	}
	if next := mustInvoice(t, e, f.customer(t, "garcia-es"), f.line(t, "seat", 1)); next.Number != "INV-0002" {
		t.Errorf("next invoice %q, want INV-0002", next.Number)
	}
}

func TestCreditNoteKeepsReverseCharge(t *testing.T) {
	f := loadFixture(t)
	e := NewEngine(Options{})
	cn := e.Credit(mustInvoice(t, e, f.customer(t, "bakker-nl"), f.line(t, "audit-pack", 2)))
	if !cn.ReverseCharge || cn.Tax != 0 || cn.Total.String() != "-240.00" {
		t.Errorf("credit note: reverse charge %v, tax %s, total %s", cn.ReverseCharge, cn.Tax, cn.Total)
	}
	if len(cn.Notes) != 2 {
		t.Errorf("notes %q", cn.Notes)
	}
}
