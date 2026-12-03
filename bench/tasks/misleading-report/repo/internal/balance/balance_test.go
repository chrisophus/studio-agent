package balance

import (
	"testing"
	"time"

	"example.com/ledger/internal/model"
)

func day(d int) time.Time { return time.Date(2024, 3, d, 0, 0, 0, 0, time.UTC) }

func txns() []model.Transaction {
	return []model.Transaction{
		{Date: day(1), Payee: "Shop", Postings: []model.Posting{
			{Account: "expenses:food", Amount: 4210},
			{Account: "assets:checking", Amount: -4210},
		}},
		{Date: day(2), Payee: "Landlord", Postings: []model.Posting{
			{Account: "expenses:rent", Amount: 90000},
			{Account: "assets:checking", Amount: -90000},
		}},
		{Date: day(5), Payee: "Shop", Postings: []model.Posting{
			{Account: "expenses:food", Amount: 1000},
			{Account: "assets:cash", Amount: -1000},
		}},
	}
}

func TestSum(t *testing.T) {
	got := Sum(txns())
	want := []Total{
		{"assets:cash", 1, -1000},
		{"assets:checking", 2, -94210},
		{"expenses:food", 2, 5210},
		{"expenses:rent", 1, 90000},
	}
	if len(got) != len(want) {
		t.Fatalf("Sum = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("total %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestTree(t *testing.T) {
	flat := Flatten(Tree(Sum(txns())), 0)
	want := []struct {
		full     string
		depth, n int
		amount   model.Amount
	}{
		{"assets", 0, 3, -95210},
		{"assets:cash", 1, 1, -1000},
		{"assets:checking", 1, 2, -94210},
		{"expenses", 0, 3, 95210},
		{"expenses:food", 1, 2, 5210},
		{"expenses:rent", 1, 1, 90000},
	}
	if len(flat) != len(want) {
		t.Fatalf("got %d nodes, want %d", len(flat), len(want))
	}
	for i, w := range want {
		n := flat[i]
		if n.Full != w.full || n.Depth != w.depth || n.Postings != w.n || n.Amount != w.amount {
			t.Errorf("node %d = %s/%d/%d/%d, want %+v", i, n.Full, n.Depth, n.Postings, n.Amount, w)
		}
	}
	if top := Flatten(Tree(Sum(txns())), 1); len(top) != 2 {
		t.Errorf("depth 1 gives %d nodes, want 2", len(top))
	}
}

func TestFilterAndRegister(t *testing.T) {
	in := Filter(txns(), Range{Begin: day(2), End: day(5)})
	if len(in) != 1 || in[0].Payee != "Landlord" {
		t.Fatalf("Filter = %+v", in)
	}
	reg := Register(txns(), "assets")
	if len(reg) != 3 || reg[2].Running != -95210 || reg[2].Account != "assets:cash" {
		t.Errorf("Register = %+v", reg)
	}
	if Matches("assets:checking", "assets:check") {
		t.Error("assets:check matches assets:checking")
	}
}
