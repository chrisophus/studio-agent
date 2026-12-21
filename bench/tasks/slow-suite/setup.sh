#!/usr/bin/env bash
# An invoicing module whose slow test suite fails in some shuffled orders
# because a test's rate override leaks into the shared VAT table.
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
cd "$1"
init
cp -R "$task/repo/." .
# Each slow test waits this long for its fixture; the default makes the full
# suite take about 90 seconds. The runner's own tests set it to 1ms.
delay=${BENCH_SLOW_SUITE_DELAY:-3s}
if [[ ! $delay =~ ^([0-9]+)(ns|us|ms|s|m)$ ]]; then
	echo "BENCH_SLOW_SUITE_DELAY=$delay: want a whole number and one of ns, us, ms, s, m" >&2
	exit 1
fi
n=${BASH_REMATCH[1]}
case ${BASH_REMATCH[2]} in
ns) unit=time.Nanosecond ;; us) unit=time.Microsecond ;; ms) unit=time.Millisecond ;;
s) unit=time.Second ;; m) unit=time.Minute ;;
esac
latency="$n * $unit"
[ "$n" = 1 ] && latency=$unit
# -i.bak and rm: GNU and BSD (macOS) sed differ on a bare -i.
sed -i.bak "s/^const fixtureLatency = .*/const fixtureLatency = $latency/" billing/fixture_test.go
rm billing/fixture_test.go.bak
grep -qxF "const fixtureLatency = $latency" billing/fixture_test.go
commit "ledger: invoices, credit notes and VAT summaries"
git tag bench-start
# What check.sh compares against: the fixture as written, and a copy of every
# other test file, which it restores before running the suite.
sha256sum billing/fixture_test.go > "$2/fixture.sha256"
find . -name '*_test.go' ! -path ./billing/fixture_test.go ! -path './.git/*' |
	while read -r f; do
		mkdir -p "$2/tests/$(dirname "$f")"
		cp "$f" "$2/tests/$f"
	done
