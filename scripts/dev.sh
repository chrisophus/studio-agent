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
# The client's first line starts node with --experimental-ffi, which an older
# node refuses with "bad option" and nothing more.
major=$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)
if [ "$major" -lt 26 ]; then
  echo "scripts/dev.sh: the terminal client needs Node 26 or newer; this shell has $(node --version 2>/dev/null || echo none) (mise.toml names it: mise install)" >&2
  exit 1
fi
[ -d tui/node_modules ] || (cd tui && npm ci)
# -C keeps the directory you ran this from as the working directory.
exec tui/src/main.ts -C "$OLDPWD" -agent "$PWD/bin/studio-agent" "$@"
