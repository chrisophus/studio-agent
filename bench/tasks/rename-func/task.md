Rename the function `Calc` in package `price` to `Total`, and update every
place that uses it, tests included. Nothing else should be renamed (in
particular `CalcTax` stays as it is). `go build ./...` and `go test ./...`
must pass afterwards.
