#!/usr/bin/env bash
# A catalogue module whose Store.Lookup is called from many packages; the
# context has to be threaded through all of them.
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
cd "$1"
init
cp -R "$task/repo/." .
commit "catalog: stores, pricing, inventory, orders and reports"
cp -R "$task/_hidden/." "$2"
# The original tests, as "directory TestName", so check.sh can see that none
# was dropped.
for f in $(git ls-files '*_test.go'); do
	sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' "$f" | sed "s|^|$(dirname "$f") |"
done > "$2/original-tests.txt"
