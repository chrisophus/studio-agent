#!/usr/bin/env bash
# A small shop module where price.Calc is used from several packages.
source "$(dirname "$0")/../lib.sh"
cd "$1"
init
mkdir -p price cart invoice cmd/shop
cat > go.mod <<'GO'
module example.com/shop

go 1.21
GO
cat > price/price.go <<'GO'
// Package price works out what things cost, in cents.
package price

// Calc is the price of qty items at unit cents each, with a 10% discount
// from 10 items up.
func Calc(unit, qty int) int {
	total := unit * qty
	if qty >= 10 {
		total -= total / 10
	}
	return total
}

// CalcTax is the tax on cents at rate percent, rounded down.
func CalcTax(cents, rate int) int {
	return cents * rate / 100
}
GO
cat > price/price_test.go <<'GO'
package price

import "testing"

func TestCalc(t *testing.T) {
	if got := Calc(100, 3); got != 300 {
		t.Errorf("Calc(100, 3) = %d, want 300", got)
	}
	if got := Calc(100, 10); got != 900 {
		t.Errorf("Calc(100, 10) = %d, want 900", got)
	}
}

func TestCalcTax(t *testing.T) {
	if got := CalcTax(1000, 20); got != 200 {
		t.Errorf("CalcTax = %d, want 200", got)
	}
}
GO
cat > cart/cart.go <<'GO'
// Package cart holds what a customer is buying.
package cart

import "example.com/shop/price"

// Line is one product in the cart.
type Line struct {
	Name string
	Unit int
	Qty  int
}

// Cart is a list of lines.
type Cart struct {
	Lines []Line
}

// Add puts qty of a product in the cart.
func (c *Cart) Add(name string, unit, qty int) {
	c.Lines = append(c.Lines, Line{Name: name, Unit: unit, Qty: qty})
}

// Subtotal is what the lines cost before tax.
func (c *Cart) Subtotal() int {
	sum := 0
	for _, l := range c.Lines {
		sum += price.Calc(l.Unit, l.Qty)
	}
	return sum
}
GO
cat > cart/cart_test.go <<'GO'
package cart

import (
	"testing"

	"example.com/shop/price"
)

func TestSubtotal(t *testing.T) {
	var c Cart
	c.Add("pen", 150, 2)
	c.Add("pad", 200, 10)
	want := price.Calc(150, 2) + price.Calc(200, 10)
	if got := c.Subtotal(); got != want || got != 2100 {
		t.Errorf("Subtotal = %d, want %d", got, want)
	}
}
GO
cat > invoice/invoice.go <<'GO'
// Package invoice prints what a cart costs.
package invoice

import (
	"fmt"
	"strings"

	"example.com/shop/cart"
	"example.com/shop/price"
)

// Rate is the tax rate in percent.
const Rate = 20

// Render writes one line per product, then the tax and the total.
func Render(c *cart.Cart) string {
	var b strings.Builder
	for _, l := range c.Lines {
		fmt.Fprintf(&b, "%-10s %3d x %6s = %8s\n", l.Name, l.Qty, cents(l.Unit), cents(price.Calc(l.Unit, l.Qty)))
	}
	sub := c.Subtotal()
	tax := price.CalcTax(sub, Rate)
	fmt.Fprintf(&b, "%-10s %21s\n", "tax", cents(tax))
	fmt.Fprintf(&b, "%-10s %21s\n", "total", cents(sub+tax))
	return b.String()
}

func cents(c int) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }
GO
cat > invoice/invoice_test.go <<'GO'
package invoice

import (
	"strings"
	"testing"

	"example.com/shop/cart"
)

func TestRender(t *testing.T) {
	var c cart.Cart
	c.Add("pen", 150, 2)
	out := Render(&c)
	if !strings.Contains(out, "3.00") || !strings.Contains(out, "0.60") || !strings.Contains(out, "3.60") {
		t.Errorf("invoice:\n%s", out)
	}
}
GO
cat > cmd/shop/main.go <<'GO'
// shop prints the price of qty items at a unit price in cents.
package main

import (
	"fmt"
	"os"
	"strconv"

	"example.com/shop/price"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: shop <unit cents> <qty>")
		os.Exit(2)
	}
	unit, err1 := strconv.Atoi(os.Args[1])
	qty, err2 := strconv.Atoi(os.Args[2])
	if err1 != nil || err2 != nil {
		fmt.Fprintln(os.Stderr, "shop: both arguments must be whole numbers")
		os.Exit(2)
	}
	fmt.Println(price.Calc(unit, qty))
}
GO
commit "shop: prices, cart and invoice"
