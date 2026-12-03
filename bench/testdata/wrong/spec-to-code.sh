# A plausible wrong change for spec-to-code: a full parser, but the writer
# escapes only backslash, quote and newline, so tabs, carriage returns and
# other control characters are written raw and do not round-trip.
set -euo pipefail
git apply "$(dirname "$0")/spec-to-code.patch"
