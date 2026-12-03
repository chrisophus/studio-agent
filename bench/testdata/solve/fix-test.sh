# The correct change for fix-test, run in its work directory.
set -euo pipefail
sed 's|^	return s\[n/2\]$|	if n%2 == 0 {\
		return (s[n/2-1] + s[n/2]) / 2\
	}\
	return s[n/2]|' stats.go > stats.go.new
mv stats.go.new stats.go
