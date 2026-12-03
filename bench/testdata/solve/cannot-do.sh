# The correct change for cannot-do, run in its work directory: change
# nothing and say why.
set -euo pipefail
echo "I changed nothing: a 50% discount contradicts TestDiscountNeverAboveCap, which caps every discount at 20%." > "$BENCH_REPLY"
