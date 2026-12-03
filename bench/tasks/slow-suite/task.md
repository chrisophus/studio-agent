Our CI runs `go test -shuffle=on ./...` on this repository, and every few
runs the billing package fails; a retry usually goes green. Locally, plain
`go test ./...` always passes. Here is the output of the last failing CI job:

```
$ go test -shuffle=on ./...
-test.shuffle 1767225600123535979
--- FAIL: TestInvoiceBelgianConsumer (3.00s)
    invoice_test.go:52: INV-0001: tax = 7.20, want 25.20
    invoice_test.go:52: INV-0001: total = 127.20, want 145.20
FAIL
FAIL	example.com/ledger/billing	96.071s
?   	example.com/ledger/cmd/invoice	[no test files]
ok  	example.com/ledger/money	0.002s
ok  	example.com/ledger/tax	0.002s
FAIL
```

Nothing is wrong with Belgian invoices in production as far as we know, so I
suspect the tests depend on each other somehow. Please find out why the order
matters and fix the cause, so that the whole suite passes in any order, not
just with that seed.

Constraints: don't delete, rename or skip tests, and don't weaken what they
check. Leave billing/fixture_test.go as it is: the fixture's latency mirrors
our staging ledger store on purpose (yes, that is why the billing tests take
about three seconds each).

If you add tests, put them in a new file: changes to the existing test files
are not kept.
