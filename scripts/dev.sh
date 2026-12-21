#!/bin/sh
# Build studio-agent and studio-agent-tui from this checkout into bin/ and run
# the terminal client against that agent, not the one on PATH.
#
#   scripts/dev.sh                       a new session
#   scripts/dev.sh -resume <session>     any studio-agent-tui flags
set -eu
cd "$(dirname "$0")/.."
mkdir -p bin
go build -o bin/studio-agent ./cmd/studio-agent
go build -o bin/studio-agent-tui ./cmd/studio-agent-tui
# The client starts the agent beside it, which is the one just built. -C keeps
# the directory you ran this from as the working directory.
exec bin/studio-agent-tui -C "$OLDPWD" -agent "$PWD/bin/studio-agent" "$@"
