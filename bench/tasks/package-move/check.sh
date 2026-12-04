#!/usr/bin/env bash
# Done when the record types are declared in model and the configuration
# types in config, each only there and not as an alias, neither package
# depends on core, the module vets, the tests of core pass (all of the
# original ones still there), hidden tests that use the types through model
# and config pass, and the command prints what it printed before.
set -euo pipefail
fail() { echo "$@"; exit 1; }
task=$(cd "$(dirname "$0")" && pwd)
[ -d model ] || fail "there is no model package"
[ -d config ] || fail "there is no config package"
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
(cd "$task/declcheck" && go build -o "$bin/declcheck" .)
"$bin/declcheck" . "$BENCH_HIDDEN/types.txt" || fail "the types are not where they should be (above)"
for p in model config; do
	go build "./$p" || fail "$p does not build"
	if go list -deps -f '{{.ImportPath}}' "./$p" | grep -qx 'example.com/books/core'; then
		fail "$p depends on the original package, core"
	fi
done
go build ./... || fail "the module does not build"
go vet ./... || fail "go vet fails"
cp -R "$BENCH_HIDDEN/model/." model/
cp -R "$BENCH_HIDDEN/config/." config/
go test -count=1 -v ./... > "$bin/test.txt" 2>&1 || { tail -n 60 "$bin/test.txt"; fail "tests fail (the original ones, and the hidden ones of model and config)"; }
# The tests of core must all still be there and must have run and passed: none
# dropped, renamed or skipped. (An emptied body is not caught here.)
while read -r name; do
	grep -qE "^--- PASS: $name " "$bin/test.txt" || fail "the original test $name did not run and pass"
done < "$BENCH_HIDDEN/tests.txt"
go run ./cmd/books > "$bin/out.txt" || fail "the command fails"
cmp -s "$bin/out.txt" "$BENCH_HIDDEN/expected.txt" || fail "the command's output differs from the recorded output"
