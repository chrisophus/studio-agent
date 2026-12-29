#!/bin/sh
# Packs the client into one executable with Bun (bun build --compile): the
# runtime, the code and OpenTUI's native library for this platform. The file
# needs neither Node nor this folder; --hot does not work in it.
#   scripts/pack.sh [out]      BUN=/path/to/bun to name the bun to use
set -eu
cd "$(dirname "$0")/.."
out=${1:-dist/studio-agent-tui}
here=$(node -p 'process.platform + "-" + process.arch')
# OpenTUI names every platform's library; only this one's is installed.
ext=$(grep -oh '@opentui/core-[a-z0-9-]\+' node_modules/@opentui/core/chunk-bun-*.js | sort -u | grep -vx "@opentui/core-$here" | sed 's/^/--external /')
# shellcheck disable=SC2086
"${BUN:-bun}" build --compile --minify --define PACKED=true $ext src/main.ts --outfile "$out"
