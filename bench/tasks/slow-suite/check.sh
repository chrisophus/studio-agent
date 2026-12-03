#!/usr/bin/env bash
# Done when the whole suite passes, with no test skipped, in the default
# order and in two shuffled orders that fail on the starting repository,
# with the repository's original test files put back as they were (tests in
# new files stay and run too) and the slow fixture untouched.
set -euo pipefail
hidden=${BENCH_HIDDEN:?BENCH_HIDDEN is not set}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
sha256sum --quiet -c "$hidden/fixture.sha256" >/dev/null 2>&1 || {
	echo "billing/fixture_test.go was changed or removed"; exit 1; }
# The original tests replace whatever the agent left at their paths, so a
# test that was deleted, renamed or weakened runs as it was written.
cp -R "$hidden/tests/." .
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
