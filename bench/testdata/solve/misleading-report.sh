# The correct change for misleading-report, run in its work directory.
set -euo pipefail
git apply "$(dirname "$0")/misleading-report.patch"
