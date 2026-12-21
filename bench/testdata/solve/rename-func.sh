# The correct change for rename-func, run in its work directory.
set -euo pipefail
for f in $(git ls-files '*.go'); do
	# perl, not sed: \b is GNU sed only (macOS has BSD sed).
	perl -pe 's/\bCalc\(/Total(/g; s/\bTestCalc\(/TestTotal(/; s|^// Calc is|// Total is|' "$f" > "$f.new"
	mv "$f.new" "$f"
done
