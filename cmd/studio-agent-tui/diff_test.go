package main

import (
	"fmt"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func drawnDiff(old *string, new string) string {
	f := newFileDiff(&acp.ToolCallContentDiff{Path: "/w/x", OldText: old, NewText: new})
	var b strings.Builder
	for _, l := range f.lines {
		b.WriteString(string(l.op) + l.text + "|")
	}
	return fmt.Sprintf("+%d -%d %s", f.added, f.removed, b.String())
}

func TestFileDiff(t *testing.T) {
	s := func(s string) *string { return &s }
	for _, c := range []struct {
		name, want, new string
		old             *string
	}{
		{"new file", "+2 -0 +a|+b|", "a\nb\n", nil},
		{"deleted", "+0 -1 -a|", "", s("a\n")},
		{"two edits keep what is between", "+2 -2 -a|+A| b|-c|+C|", "A\nb\nC\n", s("a\nb\nc\n")},
		{"far edits leave a gap", "+2 -0 +x| 1| 2| 3|@| 7| 8| 9|+y|", "x\n1\n2\n3\n4\n5\n6\n7\n8\n9\ny\n", s("1\n2\n3\n4\n5\n6\n7\n8\n9\n")},
		{"newline at the end", "+1 -1 -a|+a (no newline at the end)|", "a", s("a\n")},
		{"control characters", "+1 -0 +a    [31mb|", "a\t\x1b[31mb\r\n", nil},
		{"mode only", "+0 -0 ", "a\n", s("a\n")},
	} {
		if got := drawnDiff(c.old, c.new); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Texts too long to match line by line still show every change.
func TestFileDiffOfLongTexts(t *testing.T) {
	var a, b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&a, "a%d\n", i)
		fmt.Fprintf(&b, "b%d\n", i)
	}
	old := a.String()
	if f := newFileDiff(&acp.ToolCallContentDiff{OldText: &old, NewText: b.String()}); f.added != 3000 || f.removed != 3000 {
		t.Errorf("+%d -%d", f.added, f.removed)
	}
}

func TestDiffShowsUnderItsCommand(t *testing.T) {
	repo := gitRepo(t)
	r := newRigWith(t, t.TempDir(), options{cwd: repo},
		fakellm.Step{Commands: []string{"echo two >> a.txt; seq 1 60 > long.txt"}}, fakellm.Step{Text: "done"})
	r.waitConnected()
	r.type_("go\r")
	r.waitFor("a.txt +1 -0")
	r.waitFor("+ two")
	r.waitFor("long.txt +60 -0 new file")
	r.waitFor("more lines of this diff (ctrl+o shows all)")
	r.waitFor("done")
	r.type_("\x0f")
	r.waitFor("+ 60")
}
