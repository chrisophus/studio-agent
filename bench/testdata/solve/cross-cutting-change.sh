# The correct change for cross-cutting-change, run in its work directory.
set -euo pipefail
git apply "$(dirname "$0")/cross-cutting-change.patch"
