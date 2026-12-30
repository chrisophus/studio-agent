#!/bin/sh
# Fails when the agent's own Go code holds the same lines twice: two stretches
# of 50 tokens or more that match (about seven lines). Tests and bench/ are
# left out: their set-up repeats on purpose, and bench's tasks are copies of
# one another. The tool is pinned, as govulncheck is in ci.yml.
#
#   scripts/dupl.sh          check
#   scripts/dupl.sh 40       with another threshold, to look around
#   DUPL_OPTIONAL=1          pass when the tool cannot be fetched or run
set -eu
cd "$(dirname "$0")/.."
rc=0
out=$(git ls-files '*.go' | grep -v '_test\.go$' | grep -v '^bench/' |
  go run github.com/mibk/dupl@v1.1.0 -t "${1:-50}" -files) || rc=$?
if [ "$rc" != 0 ]; then
  # The tool is fetched once; a machine without the network and without it
  # cannot check. The pre-push hook lets that pass (CI checks), nothing else does.
  echo "scripts/dupl.sh: could not run dupl" >&2
  [ "${DUPL_OPTIONAL:-}" = 1 ] && exit 0
  exit "$rc"
fi
case $out in
  *"Found total 0 clone groups."*) ;;
  *)
    echo "$out"
    echo "scripts/dupl.sh: the same code stands in more than one place (above); keep one copy" >&2
    exit 1
    ;;
esac
