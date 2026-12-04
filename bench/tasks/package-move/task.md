`core` has grown to one package of about 120 files and 30,000 lines. Two
groups of its types are used everywhere and have to leave it, so that other
programs can use them without pulling in the rest. Move them:

- the **record types** to a new package `model` (`example.com/books/model`):
  `Account`, `Invoice`, `Payment`, `Refund`, `Customer`, `Vendor`, `Order`,
  `Shipment`, `Product`, `Receipt`, `Voucher`, `Credit`, `Debit`, `Transfer`,
  `Adjustment`, `Budget`, `Contract`, `Quote`, `Expense`, `Deposit`,
  `Withdrawal`, `Statement`, `Settlement`, `Subscription` and `Reminder`;
- the **configuration types** to a new package `config`
  (`example.com/books/config`): `Limits`, `Retry`, `Timeouts`, `Rates`,
  `Rounding`, `Currency`, `Calendar`, `Fees`, `Discounts`, `Taxes`, `Audit`,
  `Notify`, `Batch`, `Export`, `Import`, `Policy`, `Quota`, `Schedule`,
  `Locale` and `Archive`.

With each type go its constructor (`NewAccount`, `DefaultLimits`) and its
methods. Everything else (`Book`, `Engine`, `Report`, the services) stays in
`core`, which will import the two new packages.

- Neither `model` nor `config` may import `core`, directly or through
  another package. The types may be declared only in their new package: no
  type alias or copy is left behind in `core`.
- Some fields and methods of these types are unexported and are used from
  other files of `core`, and some methods reach into types that stay in
  `core`. Those have to keep working across the new package boundary, in a
  way you choose; `model` and `config` must be usable on their own.
- No change in behaviour: the `books` command prints exactly what it
  printed, and `go vet ./...` and the tests pass. Tests build values of the
  types too, so they change along with the code; keep every one of them, and
  keep what each checks.

Packages `model` and `config` will also be tested through their exported
API, as it is today: the same constructors, fields and methods that were
exported before the move.
