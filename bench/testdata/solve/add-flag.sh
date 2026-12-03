# The correct change for add-flag, run in its work directory.
set -euo pipefail
sed -e 's|^	fs.SetOutput(io.Discard)$|	fs.SetOutput(io.Discard)\
	lines := fs.Bool("lines", false, "count lines instead of words")|' \
	-e 's|^	n, err := words(in)$|	count := words\
	if *lines {\
		count = countLines\
	}\
	n, err := count(in)|' main.go > main.go.new
mv main.go.new main.go
cat >> main.go <<'GO'

// countLines counts the lines in r.
func countLines(r io.Reader) (int, error) {
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
	}
	return n, sc.Err()
}
GO
cat > lines_test.go <<'GO'
package main

import (
	"strings"
	"testing"
)

func TestCountsLines(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-lines"}, strings.NewReader("one two\nthree\n"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "2\n" {
		t.Errorf("output %q, want %q", out.String(), "2\n")
	}
}
GO
