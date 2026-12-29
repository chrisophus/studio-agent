#!/bin/sh
# Packs the client into one executable with Bun (bun build --compile): the
# runtime, the code (the shared core from ../cmd/studio-agent-web/web/core
# too) and OpenTUI's native library for the platform. The file needs neither
# Node nor this folder; -hot does not work in it.
#   scripts/pack.sh [out]                 for this machine (default dist/studio-agent-tui)
#   TARGET=darwin-arm64 scripts/pack.sh out
#                                         for another platform: linux-x64, linux-arm64,
#                                         darwin-arm64, darwin-x64; its OpenTUI library is
#                                         fetched with npm pack when it is not installed,
#                                         and Bun fetches its runtime
#   VERSION=1.2.3                         the version it reports (default: package.json's)
#   BUN=/path/to/bun                      the bun to use (default: bun on PATH)
set -eu
cd "$(dirname "$0")/.."
here=$(node -p 'process.platform + "-" + process.arch')
target=${TARGET:-$here}
out=${1:-dist/studio-agent-tui}
version=${VERSION:-$(node -p 'require("./package.json").version')}
lib=node_modules/@opentui/core-$target
if [ ! -d "$lib" ]; then
  # npm installs only this platform's library; another's is unpacked beside it.
  v=$(node -p 'require("./node_modules/@opentui/core/package.json").version')
  tmp=$(mktemp -d)
  (cd "$tmp" && npm pack --silent "@opentui/core-$target@$v" >/dev/null)
  mkdir -p "$lib"
  tar -xzf "$tmp"/*.tgz -C "$lib" --strip-components=1
  rm -rf "$tmp"
fi
# OpenTUI names every platform's library; only the target's goes in.
ext=$(grep -oh '@opentui/core-[a-z0-9-]\+' node_modules/@opentui/core/chunk-bun-*.js | sort -u | grep -vx "@opentui/core-$target" | sed 's/^/--external /')
cross=""
if [ "$target" != "$here" ]; then cross="--target=bun-$target"; fi
# shellcheck disable=SC2086
"${BUN:-bun}" build --compile --minify $cross --define PACKED=true --define "VERSION=\"$version\"" $ext src/main.ts --outfile "$out"
