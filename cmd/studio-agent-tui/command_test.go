package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	acp "github.com/coder/acp-go-sdk"
)

const heredoc = "python3 -I - <<'E'\nimport os\n\n# note\nprint(os.listdir('.'))\nE"

func toolEntry(t *testing.T, command string) entry {
	t.Helper()
	var tr transcript
	title := strings.SplitN(command, "\n", 2)[0] + " …"
	tr.apply(acp.StartToolCall("c1", title,
		acp.WithStartRawInput(map[string]any{"command": command, "timeout_s": 5})))
	return tr.entries[0]
}

func TestCollapsedHeredocNamesItsBody(t *testing.T) {
	m := newModel(nil, options{})
	e := toolEntry(t, heredoc)
	var dir string
	got := m.renderTool(e, lipgloss.NewStyle().Width(200), false, &dir)
	if !strings.Contains(got, "print(os.listdir('.'))") || !strings.Contains(got, "(6 lines)") {
		t.Errorf("collapsed line says nothing of the body:\n%s", got)
	}
	if strings.Contains(got, "import os") || strings.Count(got, "\n") != 0 {
		t.Errorf("collapsed command is not one line of what matters:\n%s", got)
	}
}

func TestExpandedShowsFullCommand(t *testing.T) {
	m := newModel(nil, options{})
	m.expanded = true
	var dir string
	got := m.renderTool(toolEntry(t, heredoc), lipgloss.NewStyle().Width(200), false, &dir)
	for _, l := range strings.Split(heredoc, "\n") {
		if l != "" && !strings.Contains(got, l) {
			t.Errorf("expanded lacks %q:\n%s", l, got)
		}
	}
}

func TestCollapsedPlainMultiLineCountsLines(t *testing.T) {
	if got := collapsedCommand("ls …", "ls\npwd"); got != "ls … (2 lines)" {
		t.Errorf("got %q", got)
	}
	if got := collapsedCommand("ls", "ls"); got != "ls" {
		t.Errorf("got %q", got)
	}
}

func TestConfirmBoxCtrlOShowsAllOfLongCommand(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 60, true
	var ls []string
	for i := 1; i <= 15; i++ {
		ls = append(ls, "line"+strings.Repeat("x", i))
	}
	m.perm = &permMsg{req: acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{
		Title: acp.PatchSet("Allow: line …"),
		Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
			"This command looks destructive: x.\nWorking directory: /p\n\n" + strings.Join(ls, "\n")))}),
	}}}
	if v := m.permView(); !strings.Contains(v, "5 more lines (ctrl+o shows all)") {
		t.Errorf("clipped prompt does not say how to see the rest:\n%s", v)
	}
	m.expanded = true
	if v := m.permView(); !strings.Contains(v, ls[14]) || strings.Contains(v, "more lines") {
		t.Errorf("expanded prompt is clipped:\n%s", v)
	}
}

func TestConfirmBoxExpandedStaysWithinTerminal(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready, m.expanded = 100, 30, true, true
	var ls []string
	for i := 1; i <= 100; i++ {
		ls = append(ls, "cmd"+strings.Repeat("x", i%7))
	}
	m.perm = &permMsg{req: acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{
		Title: acp.PatchSet("Allow: cmd …"),
		Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
			"This command looks destructive: x.\nWorking directory: /p\n\n" + strings.Join(ls, "\n")))}),
	}}}
	v := m.permView()
	if h := m.permHeight(); h >= m.height {
		t.Errorf("box is %d rows in a %d row terminal", h, m.height)
	}
	if !strings.Contains(v, "Allow this command?") || !strings.Contains(v, "looks destructive") {
		t.Errorf("title or reason cut:\n%s", v)
	}
}

func TestConfirmBoxExpandedCountsWrappedRows(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready, m.expanded = 100, 30, true, true
	var ls []string
	for i := 0; i < 20; i++ {
		ls = append(ls, strings.Repeat("y", 300))
	}
	m.perm = &permMsg{req: acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{
		Title: acp.PatchSet("Allow: cmd …"),
		Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
			"This command looks destructive: x.\nWorking directory: /p\n\n" + strings.Join(ls, "\n")))}),
	}}}
	v := m.permView()
	if h := m.permHeight(); h >= m.height {
		t.Errorf("box is %d rows in a %d row terminal", h, m.height)
	}
	if !strings.Contains(v, "Allow this command?") || !strings.Contains(v, "more lines") {
		t.Errorf("title or cut count missing:\n%s", v)
	}
}
