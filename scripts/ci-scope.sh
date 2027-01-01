#!/bin/sh
# Says how much of CI a change needs: prints "reduced" when every changed file is a
# .md file under internal/agent/prompts/, and "full" for everything else. An empty or
# unreadable list is "full". Used by .github/workflows/ci.yml, which explains the choice.
#
#   scripts/ci-scope.sh < list      one changed path a line on stdin
#   scripts/ci-scope.sh --diff REV  the files changed between REV and HEAD; "full" when git cannot say
#
# Renames are listed as a deletion and an addition (--no-renames), so a prompt moved
# outside the directory has a path outside it and the run is full.
set -u
if [ "${1:-}" = "--diff" ]; then
  [ -n "${2:-}" ] || { echo full; exit 0; }
  list=$(git diff --name-only --no-renames "$2" HEAD 2>/dev/null) || { echo full; exit 0; }
else
  list=$(cat) || { echo full; exit 0; }
fi
[ -n "$list" ] || { echo full; exit 0; }
printf '%s\n' "$list" | awk '
  NF == 0 { next }
  { seen = 1 }
  !($0 ~ /^internal\/agent\/prompts\/.+\.md$/) || $0 ~ /\.\./ { other = 1 }
  END { print (seen && !other) ? "reduced" : "full" }'
