#!/bin/sh
# Install studio-agent from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/chrisophus/studio-agent/main/install.sh | sh
#
# Environment:
#   STUDIO_AGENT_VERSION  the release to install (v1.2.3 or 1.2.3); the latest by default
#   INSTALL_DIR           where the binary goes; $HOME/.local/bin by default
#   STUDIO_AGENT_BASE_URL where release files are downloaded from, instead of the
#                         GitHub release (tests; needs STUDIO_AGENT_VERSION)
#   STUDIO_AGENT_RELEASES_URL
#                         where the latest-release lookup goes, instead of
#                         https://github.com/<repo>/releases (tests)
#   STUDIO_AGENT_OS, STUDIO_AGENT_ARCH
#                         override the detected platform (tests)
set -eu

repo=chrisophus/studio-agent

die() {
  echo "install.sh: $*" >&2
  exit 1
}

# fetch <url> <file>: download to a file, or print to stdout when the file is "-".
fetch() {
  if command -v curl >/dev/null 2>&1; then
    if [ "$2" = - ]; then curl -fsSL "$1"; else curl -fsSL -o "$2" "$1"; fi
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    die "needs curl or wget"
  fi
}

os=${STUDIO_AGENT_OS:-$(uname -s | tr '[:upper:]' '[:lower:]')}
case $os in
  linux | darwin) ;;
  *) die "no build for operating system '$os' (builds exist for linux and darwin)" ;;
esac

arch=${STUDIO_AGENT_ARCH:-$(uname -m)}
case $arch in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "no build for architecture '$arch' (builds exist for amd64 and arm64)" ;;
esac

tag=${STUDIO_AGENT_VERSION:-}
if [ -z "$tag" ]; then
  [ -z "${STUDIO_AGENT_BASE_URL:-}" ] || die "STUDIO_AGENT_BASE_URL needs STUDIO_AGENT_VERSION"
  # github.com/<repo>/releases/latest redirects to .../releases/tag/<tag>; unlike
  # the API, that is not rate-limited per address.
  url=${STUDIO_AGENT_RELEASES_URL:-https://github.com/$repo/releases}/latest
  final=
  if command -v curl >/dev/null 2>&1; then
    final=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$url" 2>/dev/null) || final=
  elif command -v wget >/dev/null 2>&1; then
    final=$(wget --max-redirect=0 --server-response -O /dev/null "$url" 2>&1 |
      sed -n 's/^[[:space:]]*[Ll]ocation:[[:space:]]*//p' | tr -d '\r' | head -n 1) || final=
  else
    die "needs curl or wget"
  fi
  case $final in
    */releases/tag/*) tag=${final##*/releases/tag/} ;;
    *) tag= ;;
  esac
  [ -n "$tag" ] || die "could not find the latest release of $repo (set STUDIO_AGENT_VERSION to a release from https://github.com/$repo/releases)"
fi
case $tag in v*) ;; *) tag=v$tag ;; esac
version=${tag#v}

base=${STUDIO_AGENT_BASE_URL:-https://github.com/$repo/releases/download/$tag}
archive=studio-agent_${version}_${os}_${arch}.tar.gz

tmp=$(mktemp -d "${TMPDIR:-/tmp}/studio-agent-install.XXXXXX")
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "Downloading studio-agent $tag for $os/$arch"
fetch "$base/$archive" "$tmp/$archive" || die "could not download $base/$archive"
fetch "$base/checksums.txt" "$tmp/checksums.txt" || die "could not download $base/checksums.txt"

want=$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/checksums.txt")
[ -n "$want" ] || die "checksums.txt has no entry for $archive"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
  got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
else
  die "needs sha256sum or shasum to verify the download"
fi
[ "$got" = "$want" ] || die "checksum mismatch for $archive (expected $want, got $got); nothing installed"

mkdir "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x" studio-agent || die "$archive has no studio-agent binary"

dir=${INSTALL_DIR:-$HOME/.local/bin}
mkdir -p "$dir"
# Copy next to the target and rename, so a running studio-agent is replaced, not overwritten.
new=$dir/.studio-agent.new
trap 'rm -rf "$tmp" "$new"' EXIT INT TERM
rm -f "$new"
cp "$tmp/x/studio-agent" "$new"
chmod 755 "$new"
mv -f "$new" "$dir/studio-agent"

echo "Installed $dir/studio-agent"
"$dir/studio-agent" version

case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Note: $dir is not on your PATH. Add it, for example: export PATH=\"$dir:\$PATH\"" ;;
esac
