The balance report prints a broken table. I ran it on the example journal
from the repository:

```
$ go run ./cmd/ledger balance examples/march.journal
ACCOUNT     POSTINGS    BALANCE
assets             9   4,095.30
  cash             2     143.20
  checking         7   3,952.10
equity             1  -3,350.00
  opening          1  -3,350.00
expenses           6   2,104.70
  food             3     118.30
  rent             1     900.00
  travel                  2   1,086.40
income             1  -2,850.00
  salary           1  -2,850.00
----------  --------  ---------
total             17       0.00
```

The `travel` row is pushed out of its columns: its numbers should sit under
POSTINGS and BALANCE like every other row. The register report has the same
problem on the travel lines. The numbers themselves look right to me, so I
think the table formatting in internal/format is broken; it seems to
miscount how wide some cells are. Other journals I have print fine.

Please fix it so the reports come out right. `go vet ./...` and
`go test ./...` must pass afterwards, and please leave examples/ as it is.
