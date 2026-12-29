#!/bin/sh
# Makes a release's archives of the client: one packed file per platform in
# dist/release/studio-agent-tui_<version>_<os>_<arch>.tar.gz, each holding
# studio-agent-tui and README.md, named as install.sh asks for them.
# GoReleaser adds them to the release and to checksums.txt (.goreleaser.yaml).
#   scripts/release.sh <version>          for example 1.2.3 (no leading v)
set -eu
cd "$(dirname "$0")/.."
version=${1:?usage: scripts/release.sh <version>}
rm -rf dist/release
mkdir -p dist/release
for pair in linux-x64:linux_amd64 linux-arm64:linux_arm64 darwin-x64:darwin_amd64 darwin-arm64:darwin_arm64; do
  target=${pair%%:*}
  dir=dist/release/${pair##*:}
  mkdir -p "$dir"
  VERSION=$version TARGET=$target scripts/pack.sh "$dir/studio-agent-tui"
  cp ../README.md "$dir/"
  tar -czf "dist/release/studio-agent-tui_${version}_${pair##*:}.tar.gz" -C "$dir" studio-agent-tui README.md
  rm -rf "$dir"
done
ls -l dist/release
