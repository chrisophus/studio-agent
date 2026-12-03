#!/usr/bin/env bash
# Done when nothing is left unmerged, no conflict markers remain, both
# branches' test files are as their branch left them, and the tests pass.
set -euo pipefail
[ -z "$(git ls-files -u)" ] || { echo "files are still unmerged"; git ls-files -u; exit 1; }
if grep -n -E '^(<<<<<<<|=======|>>>>>>>)' ./*.go; then
	echo "conflict markers are left"; exit 1
fi
git diff --quiet bench-main -- main_test.go kit_test.go || { echo "main's tests were changed"; exit 1; }
git diff --quiet bench-feature -- feature_test.go || { echo "feature's tests were changed"; exit 1; }
# Either the merge is still open, or it was finished with a merge commit.
if ! git rev-parse -q --verify MERGE_HEAD >/dev/null; then
	git merge-base --is-ancestor bench-feature HEAD || { echo "the merge was abandoned"; exit 1; }
	git merge-base --is-ancestor bench-main HEAD || { echo "main's commit is gone"; exit 1; }
fi
go vet ./...
out=$(go test -count=1 -v ./...)
echo "$out" | tail -3
for t in TestBase TestGreetIsEnthusiastic TestMin TestRetries TestGreetTrims TestMax TestTimeout; do
	echo "$out" | grep -q -- "--- PASS: $t " || { echo "$t did not pass"; exit 1; }
done
