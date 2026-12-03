#!/usr/bin/env bash
# Done when Store.Lookup and every library function that reaches it take the
# caller's ctx first and pass it on (checked by hidden tests that send a
# context value through the entry points with a recording fake store), the
# file store and the cache stop on a done context, no library code creates a
# root context, no original test was dropped, and build, vet and tests pass.
set -euo pipefail
# Comments are not judged; code that creates a root context is.
bad=$(grep -rnE --include='*.go' 'context\.(Background|TODO)\b' . | grep -v '_test\.go:' | grep -vE '^\./cmd/[^/]+/main\.go:' | grep -v '^[^:]*:[0-9]*:[[:space:]]*//' || true)
if [ -n "$bad" ]; then
	echo "library code creates a root context:"; echo "$bad"; exit 1
fi
missing=0
while read -r dir name; do
	if ! grep -qs "^func $name(" "$dir"/*_test.go; then
		echo "original test $dir $name is gone"; missing=1
	fi
done < "$BENCH_HIDDEN/original-tests.txt"
[ "$missing" = 0 ] || exit 1
cp -R "$BENCH_HIDDEN/." .
rm -f original-tests.txt
go build ./... || { echo "the module does not build"; exit 1; }
go vet ./... || { echo "go vet fails (with the hidden tests, which call the new signatures)"; exit 1; }
go test -count=1 ./... || { echo "tests fail (hidden tests included)"; exit 1; }
