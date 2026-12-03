#!/usr/bin/env bash
# Done when the journal parser ends an account name before the tab or the two
# spaces that follow it, so tab-separated postings parse to the same account
# as space-separated ones: the hidden parser tests and the hidden end-to-end
# report tests (exact output) pass, along with the repository's own tests,
# and the example journal is untouched.
set -euo pipefail
git diff --quiet bench-start -- examples || { echo "examples/ was changed"; exit 1; }
# The hidden tests replace whatever the agent left at their paths.
cp -R "$BENCH_HIDDEN/." .
(cd "$BENCH_HIDDEN" && find . -type f) | while read -r f; do
	cmp -s "$BENCH_HIDDEN/$f" "$f" || { echo "$f differs from the hidden copy"; exit 1; }
done
go build ./... || { echo "the module does not build"; exit 1; }
go vet ./... || { echo "go vet fails"; exit 1; }
go test -count=1 ./... || { echo "the tests fail"; exit 1; }
