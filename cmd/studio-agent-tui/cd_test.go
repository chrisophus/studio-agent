package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// A call's leading "cd <dir> && " is left out; the directory is named only
// when it changes from the call before; ctrl+o shows the command as run.
func TestCallsDropTheirLeadingCd(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 120
	m.busy = true // commands that run are not folded
	m.tr.add(entry{kind: kindUser, text: "go"})
	for i, title := range []string{
		"cd /tmp/wt/cmd && go test ./x",
		"cd /tmp/wt/cmd && sed -n 1,9p a.go",
		"cd /tmp/other; ls",
		"git status",
		"cd /tmp/wt/cmd && make",
	} {
		id := acp.ToolCallId(string(rune('a' + i)))
		m.tr.apply(acp.StartToolCall(id, title, acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	}
	out := ansi.ReplaceAllString(m.render(), "")
	if n := strings.Count(out, "cd /tmp"); n != 0 {
		t.Errorf("%d calls show their cd:\n%s", n, out)
	}
	for _, s := range []string{"$ go test ./x  in /tmp/wt/cmd", "$ sed -n 1,9p a.go", "$ ls  in /tmp/other", "$ git status", "$ make  in /tmp/wt/cmd"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "a.go  in") {
		t.Errorf("the directory is named again though it did not change:\n%s", out)
	}
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if out := m.render(); !strings.Contains(out, "$ cd /tmp/wt/cmd && sed -n 1,9p a.go") {
		t.Errorf("ctrl+o does not show the command as run:\n%s", out)
	}
}

func TestSplitCd(t *testing.T) {
	for _, c := range []struct{ in, dir, rest string }{
		{"cd /a && ls", "/a", "ls"},
		{`cd "/a b" && ls`, "/a b", "ls"},
		{"cd /a; ls", "/a", "ls"},
		{"cd /a", "", "cd /a"},
		{"cd /a && ", "", "cd /a && "},
		{"cd /a || exit && ls", "", "cd /a || exit && ls"},
		{"cdx && ls", "", "cdx && ls"},
	} {
		if d, r := splitCd(c.in); d != c.dir || r != c.rest {
			t.Errorf("splitCd(%q) = %q, %q; want %q, %q", c.in, d, r, c.dir, c.rest)
		}
	}
}
