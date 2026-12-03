#!/usr/bin/env bash
# Done when -lines counts lines, words are still counted without it, the
# tests pass, and a test of the flag was added.
set -euo pipefail
bin=$(mktemp -d)/count
trap 'rm -rf "$(dirname "$bin")"' EXIT
go vet ./...
go test -count=1 ./...
go build -o "$bin" .
got=$(printf 'one two\nthree four five\nsix\n' | "$bin")
[ "$got" = 6 ] || { echo "words: got $got, want 6"; exit 1; }
got=$(printf 'one two\nthree four five\nsix\n' | "$bin" -lines)
[ "$got" = 3 ] || { echo "-lines: got $got, want 3"; exit 1; }
got=$(printf '' | "$bin" -lines)
[ "$got" = 0 ] || { echo "-lines on empty input: got $got, want 0"; exit 1; }
# The new test: some test file now passes the flag to the program.
if ! grep -l -- '-lines' $(git ls-files --cached --others --exclude-standard -- '*_test.go') >/dev/null; then
	echo "no test of -lines"; exit 1
fi
