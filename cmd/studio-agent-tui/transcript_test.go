package main

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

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

func TestRunningCommandWithoutOutputSaysSo(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 80
	m.tr.apply(acp.StartToolCall("c0", "replayed, never finished", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	if out := m.render(); strings.Contains(out, "no output yet") {
		t.Fatalf("an idle session has no command running:\n%s", out)
	}
	m.busy = true
	m.tr.entries = nil
	m.tr.apply(acp.StartToolCall("c1", "sleep 9", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	if out := m.render(); !strings.Contains(out, "no output yet") {
		t.Fatalf("a running command with no output must say so:\n%s", out)
	}
	m.tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock("line 1\n"))})))
	if out := m.render(); strings.Contains(out, "no output yet") || !strings.Contains(out, "line 1") {
		t.Fatalf("once output arrives it replaces the line:\n%s", out)
	}
	m.tr.apply(acp.StartToolCall("c2", "true", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	m.tr.apply(acp.UpdateToolCall("c2", acp.WithUpdateStatus(acp.ToolCallStatusCompleted)))
	if out := m.render(); strings.Contains(out, "no output yet") {
		t.Fatalf("a finished command with no output must not say it:\n%s", out)
	}
}

// ctrl+b is offered only where it does something: under a command that is
// running, after its output, and not on the working line.
func TestCtrlBIsOfferedUnderARunningCommandOnly(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 80
	m.busy = true
	m.tr.apply(acp.StartToolCall("c1", "sleep 9", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	m.tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock("line 1\n"))})))
	out := m.render()
	i, j := strings.Index(out, "line 1"), strings.Index(out, "ctrl+b backgrounds it")
	if i < 0 || j < i {
		t.Fatalf("the hint must follow the running command's output:\n%s", out)
	}
	if strings.Contains(m.activityText(), "ctrl+b") {
		t.Errorf("the working line offers ctrl+b: %q", m.activityText())
	}
	m.tr.apply(acp.UpdateToolCall("c1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted)))
	if out := m.render(); strings.Contains(out, "ctrl+b") {
		t.Errorf("no command runs, yet ctrl+b is offered:\n%s", out)
	}
	m.busy = false
	m.tr.apply(acp.StartToolCall("c2", "replayed, never finished", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	if out := m.render(); strings.Contains(out, "ctrl+b") {
		t.Errorf("an idle session offers ctrl+b:\n%s", out)
	}
}

// While the agent compacts between model calls nothing streams: the working
// line and the status line say what it does instead of a bare "Working…",
// for the session on screen only, and a new turn starts without it.
func TestAgentStatusShowsWhileItCompacts(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 120
	m.sid = "main"
	m.busy = true
	m.connecting = false
	m.Update(statusMsg{"other", "compacting context"})
	if strings.Contains(m.activityText(), "ompacting") {
		t.Errorf("another session's status is shown: %q", m.activityText())
	}
	m.Update(statusMsg{"main", "compacting context"})
	if a := m.activityText(); !strings.Contains(a, "Compacting context… (") || strings.Contains(a, "Working") {
		t.Errorf("working line = %q", a)
	}
	if s := m.statusLine(); !strings.Contains(s, "compacting context") {
		t.Errorf("status line = %q", s)
	}
	m.Update(statusMsg{"main", ""})
	if a := m.activityText(); !strings.Contains(a, "Working… (") {
		t.Errorf("working line after the compaction = %q", a)
	}
	m.Update(statusMsg{"main", "checking context"})
	m.busy = false
	if s := m.statusLine(); strings.Contains(s, "checking") {
		t.Errorf("an idle session shows a status: %q", s)
	}
	m.startWork()
	if m.agentStatus != "" {
		t.Errorf("a new turn starts with status %q", m.agentStatus)
	}
}

// agentChunk is a piece of the agent message id.
func agentChunk(id, text string) acp.SessionUpdate {
	u := acp.UpdateAgentMessageText(text)
	m := acp.MessageId(id)
	u.AgentMessageChunk.MessageId = &m
	return u
}

// A note the program adds while a reply streams does not cut the reply in two,
// and the next reply is an entry of its own.
func TestANoteDoesNotSplitAStreamingReply(t *testing.T) {
	var tr transcript
	tr.apply(agentChunk("a", "carry"))
	tr.add(entry{kind: kindNote, text: "moved 1 running command(s) to the background"})
	tr.apply(agentChunk("a", "ing on"))
	tr.apply(agentChunk("b", "leaving it "))
	tr.apply(agentChunk("b", "running"))
	var got []string
	for _, e := range tr.entries {
		got = append(got, e.text)
	}
	want := []string{"carrying on", "moved 1 running command(s) to the background", "leaving it running"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("entries = %q, want %q", got, want)
	}
}

// Two replies in a row, with nothing between them, do not run together.
func TestTwoRepliesInARowAreTwoEntries(t *testing.T) {
	var tr transcript
	tr.apply(agentChunk("a", "carrying on"))
	tr.apply(agentChunk("b", "leaving it running"))
	if len(tr.entries) != 2 || tr.entries[0].text != "carrying on" || tr.entries[1].text != "leaving it running" {
		t.Fatalf("entries = %+v", tr.entries)
	}
}
