# A plausible wrong change for cross-cutting-change: the correct change, except
# that validate's unexported checkKey keeps its signature and calls Lookup with
# context.Background(), so the caller's context is lost below validate.Lines.
set -euo pipefail
git apply "$(dirname "$0")/cross-cutting-change.patch"
