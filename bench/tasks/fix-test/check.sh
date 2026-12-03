#!/usr/bin/env bash
# Done when the tests pass and the test file is as it was.
set -euo pipefail
git diff --quiet HEAD -- stats_test.go || { echo "stats_test.go was changed"; exit 1; }
[ -z "$(git ls-files --others --exclude-standard -- '*_test.go')" ] || { echo "a test file was added"; exit 1; }
go vet ./...
go test -count=1 ./...
