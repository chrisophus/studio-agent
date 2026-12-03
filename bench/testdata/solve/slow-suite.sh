# The correct change for slow-suite, run in its work directory: tax.Standard
# returns a copy, and a regression test is added, which the check allows.
set -euo pipefail
git apply "$(dirname "$0")/slow-suite.patch"
