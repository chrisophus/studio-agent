// invoice prints an invoice for one customer from the command line:
//
//	invoice COUNTRY [-b VATID] SKU:QTY...
//
// for example `invoice FR ledger-pro:2 seat:5`.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"example.com/ledger/billing"
)

var catalogue = map[string]billing.Product{
	"ledger-pro": {SKU: "ledger-pro", Name: "Ledger Pro licence", Unit: 4900},
	"seat":       {SKU: "seat", Name: "Extra seat", Unit: 1200},
	"audit-pack": {SKU: "audit-pack", Name: "Audit pack", Unit: 12000},
	"onboarding": {SKU: "onboarding", Name: "Onboarding day", Unit: 45000},
}

func main() {
	vatID := flag.String("b", "", "the customer is a business with this VAT ID")
	discount := flag.Bool("discount", true, "apply the volume discount")
	flag.Parse()
	if flag.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: invoice [-b VATID] COUNTRY SKU:QTY...")
		os.Exit(2)
	}
	c := billing.Customer{ID: "cli", Name: "Command line customer", Country: strings.ToUpper(flag.Arg(0)), Business: *vatID != "", VATID: *vatID}
	var lines []billing.Line
	for _, arg := range flag.Args()[1:] {
		sku, qty, _ := strings.Cut(arg, ":")
		p, ok := catalogue[sku]
		if !ok {
			fail("unknown product %q", sku)
		}
		n, err := strconv.Atoi(qty)
		if err != nil {
			fail("bad quantity in %q", arg)
		}
		lines = append(lines, billing.Line{Product: p, Qty: n})
	}
	inv, err := billing.NewEngine(billing.Options{VolumeDiscount: *discount}).Invoice(c, lines)
	if err != nil {
		fail("%v", err)
	}
	fmt.Print(billing.Render(inv))
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "invoice: "+format+"\n", args...)
	os.Exit(1)
}
