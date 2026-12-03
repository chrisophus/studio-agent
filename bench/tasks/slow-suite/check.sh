#!/usr/bin/env bash
# Done when the whole suite passes, with no test skipped, in the default
# order and in two shuffled orders that fail on the starting repository,
# while every test still exists and the slow fixture is untouched.
set -euo pipefail
hidden=${BENCH_HIDDEN:?BENCH_HIDDEN is not set}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
sha256sum --quiet -c "$hidden/fixture.sha256" >/dev/null 2>&1 || {
	echo "billing/fixture_test.go was changed or removed"; exit 1; }
go test -count=1 -list . ./... | sed -E 's/[[:space:]]+[0-9.]+s$//' > "$tmp/tests.now" || {
	echo "the tests do not build"; exit 1; }
diff "$hidden/tests.txt" "$tmp/tests.now" || { echo "the list of tests changed"; exit 1; }
go vet ./... || { echo "go vet fails"; exit 1; }
log="$tmp/test.log"
for order in off 1767225600123535979 1767225600123488465; do
	if ! go test -count=1 -v -shuffle="$order" ./... > "$log" 2>&1; then
		grep -E -- '^(--- FAIL|FAIL|panic)|_test\.go:[0-9]+:' "$log" | head -n 20
		echo "the suite fails with -shuffle=$order"; exit 1
	fi
	if grep -- '--- SKIP' "$log"; then
		echo "tests are skipped with -shuffle=$order"; exit 1
	fi
done
