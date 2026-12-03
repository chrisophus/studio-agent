#!/usr/bin/env bash
# The studio's checks for this repository: `check.sh vet` and `check.sh test`.
set -euo pipefail
cd "$(dirname "$0")/.."
case "${1:-}" in
  vet)
    unformatted=$(gofmt -l .)
    if [ -n "$unformatted" ]; then
      echo "not gofmt-formatted:"; echo "$unformatted"; exit 1
    fi
    go vet ./...
    ;;
  test)
    go build -o bin/studio-agent ./cmd/studio-agent
    go test -race -count=1 ./...
    ;;
  *) echo "usage: check.sh vet|test" >&2; exit 2 ;;
esac
