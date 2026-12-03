# The correct change for rename-func, run in its work directory.
set -euo pipefail
for f in $(git ls-files '*.go'); do
	sed -e 's/\bCalc(/Total(/g' -e 's/\bTestCalc(/TestTotal(/' -e 's|^// Calc is|// Total is|' "$f" > "$f.new"
	mv "$f.new" "$f"
done
