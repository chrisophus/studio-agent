# A plausible wrong change for misleading-report: it trims trailing blanks from table cells in internal/format, so the reported table lines up, but the parser still keeps the tab in the account name.
set -euo pipefail
git apply "$(dirname "$0")/misleading-report.patch"
