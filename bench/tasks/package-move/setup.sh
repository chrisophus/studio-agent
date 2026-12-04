#!/usr/bin/env bash
# One Go package, core, of about 120 files and 30k lines, in which 25 record
# types and 20 configuration types are used at about 3,000 places, generated
# from the templates in gen/. The hidden directory gets the hidden tests of
# the two packages the types move to (model/, config/), the list of the types
# (types.txt), the names of the original tests (tests.txt) and the recorded
# output of the command (expected.txt).
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
work=$(cd "$1" && pwd)
hidden=$(cd "$2" && pwd)
(cd "$task/gen" && go run . -out "$work" -hidden "$hidden")
cd "$work"
go run ./cmd/books > "$hidden/expected.txt"
init
commit "books: one package, core, with records and configuration"
