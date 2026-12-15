package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	acp "github.com/coder/acp-go-sdk"
)

func TestChunksOfOneMessageJoin(t *testing.T) {
	var tr transcript
	tr.apply(acp.UpdateAgentThoughtText("think "))
	tr.apply(acp.UpdateAgentThoughtText("hard"))
	tr.apply(acp.UpdateAgentMessageText("Hel"))
	tr.apply(acp.UpdateAgentMessageText("lo"))
	if len(tr.entries) != 2 || tr.entries[0].text != "think hard" || tr.entries[1].text != "Hello" {
		t.Fatalf("entries = %+v", tr.entries)
	}
}

func TestToolCallUpdateReplacesOutput(t *testing.T) {
	var tr transcript
	tr.apply(acp.StartToolCall("c1", "ls", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock("a"))})))
	tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock("a\nb"))})))
	e := tr.entries[0]
	if e.text != "a\nb" || e.status != acp.ToolCallStatusInProgress {
		t.Fatalf("entry = %+v", e)
	}
	tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted)))
	if tr.entries[0].status != acp.ToolCallStatusCompleted || tr.entries[0].text != "a\nb" {
		t.Fatalf("a status-only update must keep the output: %+v", tr.entries[0])
	}
}

func TestUpdateOfUnknownCallIsIgnored(t *testing.T) {
	var tr transcript
	tr.apply(acp.UpdateToolCall("nope", acp.WithUpdateStatus(acp.ToolCallStatusFailed)))
	if len(tr.entries) != 0 {
		t.Fatal("an update for a call never started made an entry")
	}
}

func TestSettleFailsRunningCalls(t *testing.T) {
	var tr transcript
	tr.apply(acp.StartToolCall("c1", "sleep", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	tr.settle()
	if tr.entries[0].status != acp.ToolCallStatusFailed {
		t.Fatalf("status = %v", tr.entries[0].status)
	}
}

func TestUsageUpdate(t *testing.T) {
	var tr transcript
	tr.apply(acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Used: 10, Size: 100, Cost: &acp.Cost{Amount: 0.5, Currency: "USD"}}})
	if u := tr.usage; !u.known || u.used != 10 || u.size != 100 || u.cost != 0.5 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestUserLineHasBackgroundAndFullWidth(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(prev)
	out := renderUser("hello\nsecond line that wraps around", 20)
	lines := strings.Split(out, "\n")
	if len(lines) < 3 {
		t.Fatalf("lines = %q", lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, "\x1b[") || !strings.Contains(l, ";48;5;") && !strings.Contains(l, "48;5;") {
			t.Errorf("no background in %q", l)
		}
		if w := lipgloss.Width(l); w != 20 {
			t.Errorf("width %d, want 20: %q", w, l)
		}
	}
}
