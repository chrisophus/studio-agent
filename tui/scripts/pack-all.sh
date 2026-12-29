#!/bin/sh
# Packs the client for each platform a release carries, into
# dist/studio-agent-tui-<os>-<arch>. Each needs its OpenTUI library and Bun's
# runtime for it, which are fetched (npm, Bun) when missing.
#   scripts/pack-all.sh [platform...]     default: linux-x64 linux-arm64 darwin-arm64
set -eu
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || set -- linux-x64 linux-arm64 darwin-arm64
for t in "$@"; do
  TARGET=$t scripts/pack.sh "dist/studio-agent-tui-$t"
done
