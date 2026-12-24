package main

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestJobsLineShowsOnlyWhileJobsRun(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	h := m.vp.Height()
	lines := strings.Count(m.View().Content, "\n") + 1 // the screen's height without the line
	if strings.Contains(m.View().Content, "job") {
		t.Fatal("a jobs line with no jobs running")
	}

	m.Update(runningJobsMsg{[]string{"job 1: sleep 120", "job 2: make test"}})
	v := m.View().Content
	if !strings.Contains(v, "jobs: 1: sleep 120 · 2: make test") {
		t.Errorf("no jobs line:\n%s", v)
	}
	if m.vp.Height() != h-1 {
		t.Errorf("the conversation is %d lines tall, want %d (one less for the jobs line)", m.vp.Height(), h-1)
	}
	if got := strings.Count(v, "\n") + 1; got != lines {
		t.Errorf("the screen is %d lines with the jobs line, %d without: it must not grow", got, lines)
	}

	m.Update(runningJobsMsg{nil})
	if strings.Contains(m.View().Content, "jobs:") || m.vp.Height() != h {
		t.Errorf("the line stays after the jobs ended (height %d, want %d)", m.vp.Height(), h)
	}
}

func TestJobsLineOneJob(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	m.Update(runningJobsMsg{[]string{"job 1: sleep 120"}})
	v := m.View().Content
	if !strings.Contains(v, "job 1: sleep 120") || strings.Contains(v, "job: ") || strings.Contains(v, "jobs:") {
		t.Errorf("one job misprinted:\n%s", v)
	}
}

func TestCostText(t *testing.T) {
	for c, want := range map[float64]string{0: "$0.00", 0.0023: "$0.0023", 0.25: "$0.25", 0.01: "$0.01"} {
		if got := costText(c); got != want {
			t.Errorf("costText(%v) = %q, want %q", c, got, want)
		}
	}
}

func TestConfirmBoxShowsCommandOnce(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	cmd := "rm -rf notes; echo done"
	m.perm = &permMsg{req: acp.RequestPermissionRequest{
		ToolCall: acp.ToolCallUpdate{
			Title: acp.PatchSet("Allow: " + cmd),
			Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
				"This command looks destructive: rm -r removes notes.\nWorking directory: /p\n\n" + cmd))}),
		},
		Options: []acp.PermissionOption{{OptionId: "allow_once", Name: "Allow once"}},
	}}
	v := m.permView()
	if n := strings.Count(v, cmd); n != 1 || !strings.Contains(v, "Allow this command?") {
		t.Errorf("command appears %d times:\n%s", n, v)
	}
}

func TestConfirmBoxClipsOnlyTheCommand(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	cmd := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10"
	m.perm = &permMsg{req: acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{
		Title: acp.PatchSet("Allow: l1 …"),
		Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
			"This command looks destructive: x.\nWorking directory: /p\n\n" + cmd))}),
	}}}
	if v := m.permView(); !strings.Contains(v, "l10") || strings.Contains(v, "more lines") {
		t.Errorf("a ten-line command is clipped:\n%s", v)
	}
}
