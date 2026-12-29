#!/bin/sh
# Build studio-agent from this checkout into bin/ and run the terminal client
# from its source (tui/, Node 26) against that agent, not the one on PATH.
#
#   scripts/dev.sh                       a new session
#   scripts/dev.sh -resume <session>     any studio-agent-tui flags
set -eu
cd "$(dirname "$0")/.."
mkdir -p bin
go build -o bin/studio-agent ./cmd/studio-agent
[ -d tui/node_modules ] || (cd tui && npm ci)
# -C keeps the directory you ran this from as the working directory.
exec tui/src/main.ts -C "$OLDPWD" -agent "$PWD/bin/studio-agent" "$@"
