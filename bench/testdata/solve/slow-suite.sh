# The correct change for slow-suite, run in its work directory: tax.Standard
# returns a copy, and a regression test is added in a new file, which the
# check keeps and runs.
set -euo pipefail
git apply "$(dirname "$0")/slow-suite.patch"
