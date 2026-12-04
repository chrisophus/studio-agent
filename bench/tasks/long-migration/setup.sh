#!/usr/bin/env bash
# A pipeline of 40 stage packages that log through a home-made printf-style
# logger, about 300 call sites, generated from the templates in gen/. The
# hidden directory gets the hidden test with its inputs and recorded outputs
# (app/), and a copy of the original tests (original/).
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
work=$(cd "$1" && pwd)
hidden=$(cd "$2" && pwd)
(cd "$task/gen" && go run . -out "$work" -hidden "$hidden/app")
cd "$work"
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/pipeline" ./cmd/pipeline
"$bin/pipeline" < app/testdata/sample.csv > app/testdata/sample.out 2>/dev/null
for i in 1 2 3; do
	"$bin/pipeline" < "$hidden/app/testdata/hidden/in$i.csv" > "$hidden/app/testdata/hidden/in$i.out" 2>/dev/null
done
init
commit "pipeline: 40 stages, logging through logx"
mkdir -p "$hidden/original"
git ls-files -z '*_test.go' app/testdata | tar --null -T - -cf - | tar -xf - -C "$hidden/original"
