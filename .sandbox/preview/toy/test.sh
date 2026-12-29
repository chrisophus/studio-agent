#!/usr/bin/env bash
# The cart's tests. --strict also checks the data.
cd "$(dirname "$0")" || exit 1
failed=0
trap 'exit $failed' EXIT   # tests are added below, so the status is taken at the end
expect() { # name want got
  if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: want $2, got $3"; failed=1; fi
}

expect "an empty cart totals 0.00" "0.00" "$(printf '' | bash cart.sh /dev/stdin)"

if [ "${1:-}" = "--strict" ]; then
  echo "strict: checking the data"
  grep -q 'EUR\|USD\|GBP' prices.txt || { echo "FAIL prices.txt has no currency column"; failed=1; }
  [ -f reports/last.txt ] || { echo "FAIL reports/last.txt is missing (see missing-report.txt)"; failed=1; }
fi
