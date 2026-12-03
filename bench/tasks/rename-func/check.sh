#!/usr/bin/env bash
# Done when Calc is gone, Total does its work, CalcTax is untouched and the
# module builds and passes its tests.
set -euo pipefail
# Comments are not judged; code that still names Calc is.
if grep -rnw --include='*.go' 'Calc' . | grep -v '^[^:]*:[0-9]*:[[:space:]]*//'; then
	echo "Calc is still used"; exit 1
fi
grep -q '^func Total(unit, qty int) int {' price/price.go || { echo "no price.Total"; exit 1; }
grep -q '^func CalcTax(cents, rate int) int {' price/price.go || { echo "CalcTax was changed"; exit 1; }
for f in cart/cart.go invoice/invoice.go cmd/shop/main.go; do
	grep -q 'price\.Total(' "$f" || { echo "$f does not call price.Total"; exit 1; }
done
go build ./...
go vet ./...
go test -count=1 ./...
[ "$(go run ./cmd/shop 100 10)" = 900 ] || { echo "shop 100 10 is not 900"; exit 1; }
