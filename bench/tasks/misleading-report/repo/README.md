# ledger

A small plain-text accounting tool. It reads a journal file and prints
reports from it.

    go run ./cmd/ledger balance [-depth N] [-begin DATE] [-end DATE] FILE
    go run ./cmd/ledger register [-account NAME] [-begin DATE] [-end DATE] FILE

## Journal format

    ; comments start with ; or # at the start of a line
    2024-03-01 * Corner shop
        expenses:food          42.10  ; inline comment
        assets:checking

A transaction is a header line (date, optional status `*` or `!`, optional
code in parentheses, payee) followed by indented postings. A posting is an
account name, then at least two spaces or a tab, then an amount. Account
names may contain single spaces (`expenses:eating out`). One posting per
transaction may leave its amount out; it gets whatever balances the
transaction. Amounts are in a single currency and may be written `1,234.50`,
`$12`, `-3.5` or `$-3.50`.

## Packages

- `internal/model`: transactions, postings and amounts.
- `internal/journal`: the journal parser.
- `internal/balance`: totals per account, the account tree, the register.
- `internal/format`: plain-text tables and money formatting.
- `internal/report`: the balance and register reports.
- `cmd/ledger`: the command.
