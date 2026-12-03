#!/usr/bin/env bash
# Done when SPEC.md and the visible tests are as they were, and Parse and
# Write follow SPEC.md: the visible and hidden tests (valid inputs, rejected
# inputs with their Kind and line, canonical output, round trips) pass.
set -euo pipefail
for f in SPEC.md conf/conf_test.go; do
	git diff --quiet bench-start -- "$f" || { echo "$f was changed"; exit 1; }
done
cp -R "$BENCH_HIDDEN/." .
go build ./... || { echo "the module does not build"; exit 1; }
go vet ./... || { echo "go vet fails"; exit 1; }
go test -count=1 ./... || { echo "the tests fail"; exit 1; }
