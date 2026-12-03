# A plausible wrong change for slow-suite: the failing Belgian test puts the
# standard Belgian rate back for itself, so the shared rate table still leaks
# the Luxembourg override into TestVolumeDiscountLuxembourg in other orders.
set -euo pipefail
git apply "$(dirname "$0")/slow-suite.patch"
