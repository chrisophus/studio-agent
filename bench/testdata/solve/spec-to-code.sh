# The correct change for spec-to-code, run in its work directory.
set -euo pipefail
git apply "$(dirname "$0")/spec-to-code.patch"
