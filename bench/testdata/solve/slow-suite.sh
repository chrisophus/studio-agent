# The correct change for slow-suite, run in its work directory.
set -euo pipefail
git apply "$(dirname "$0")/slow-suite.patch"
