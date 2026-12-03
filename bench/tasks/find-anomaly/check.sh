#!/usr/bin/env bash
# Done when answer.txt names node-27.log and the logs are untouched.
set -euo pipefail
[ -f answer.txt ] || { echo "no answer.txt"; exit 1; }
answer=$(tr -d '[:space:]' < answer.txt)
[ "${answer##*/}" = node-27.log ] || { echo "answer.txt says '$answer'"; exit 1; }
git diff --quiet HEAD -- logs || { echo "the logs were changed"; exit 1; }
