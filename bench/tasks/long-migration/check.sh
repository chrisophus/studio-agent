#!/usr/bin/env bash
# Done when logx is gone and nothing imports it, no slog call has a format
# verb in its message, the module builds, and its tests pass: the original
# tests, put back as they were, and hidden ones that run the program on three
# inputs and compare its output with the recorded one, check that no logged
# message has a format verb, and check a sample of 20 of the original log
# calls for their message, level and keys, and one hidden test per stage
# package of the change request in its CHANGE.md.
set -euo pipefail
fail() { echo "$@"; exit 1; }
[ ! -e logx ] || fail "the logx package is still there"
users=$(grep -rlE --include='*.go' '"example.com/pipeline/logx"' . || true)
[ -z "$users" ] || fail "still importing logx: $users"
# The first string literal of a slog call, on its line: the message, or a
# format that builds it.
verbs=$(grep -rnE --include='*.go' 'slog\.[A-Z][A-Za-z]*\([^"]*"[^"]*%[-+# 0-9.]*[a-zA-Z]' . | grep -v '_test\.go:' || true)
[ -z "$verbs" ] || fail "slog calls with a format verb in the message: $verbs"
cp -R "$BENCH_HIDDEN/original/." .
go build ./... || fail "the module does not build"
cp -R "$BENCH_HIDDEN/app/." app/
cp -R "$BENCH_HIDDEN/stages/." stages/
go test -count=1 ./... || fail "tests fail (the original tests, put back as they were, and the hidden ones, among them each stage's TestHiddenChangeRequest)"
