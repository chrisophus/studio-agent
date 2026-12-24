package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// call adds a finished call with its output to m's conversation.
func call(m *model, id, title, out string, status acp.ToolCallStatus) {
	m.tr.apply(acp.StartToolCall(acp.ToolCallId(id), title, acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	m.tr.apply(acp.UpdateToolCall(acp.ToolCallId(id), acp.WithUpdateStatus(status),
		acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(out))})))
}

// Older turns fold their commands and reasoning into a line; prompts,
// replies, notes and the latest turn show in full; ctrl+o shows everything.
func TestOlderTurnsFoldTheirWork(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 100
	m.tr.add(entry{kind: kindUser, text: "first prompt"})
	m.tr.apply(acp.UpdateAgentThoughtText("old thinking"))
	call(m, "c1", "grep old", "old output", acp.ToolCallStatusCompleted)
	m.tr.add(entry{kind: kindNote, text: "answered: Allow once", ofCall: true})
	call(m, "c2", "false", "old failure", acp.ToolCallStatusFailed)
	m.tr.apply(acp.UpdateAgentMessageText("interim reply"))
	m.tr.apply(acp.UpdateAgentThoughtText("more old thinking"))
	m.tr.add(entry{kind: kindNote, text: "recap: kept note"})
	m.tr.apply(acp.UpdateAgentMessageText("first reply"))
	m.tr.add(entry{kind: kindUser, text: "second prompt"})
	m.tr.apply(acp.UpdateAgentThoughtText("new thinking"))
	call(m, "c3", "grep new", "new output", acp.ToolCallStatusCompleted)
	m.tr.add(entry{kind: kindUser, text: "a steer  (steer)", steer: true})
	m.tr.apply(acp.UpdateAgentMessageText("second reply"))

	out := m.render()
	for _, s := range []string{"first prompt", "interim reply", "recap: kept note", "first reply", "second prompt",
		"new thinking", "grep new", "new output", "a steer", "second reply",
		"▸ 2 commands (1 failed), 1 thought (ctrl+o shows them)", "▸ 1 thought (ctrl+o shows them)"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q:\n%s", s, out)
		}
	}
	for _, s := range []string{"old thinking", "grep old", "old output", "old failure", "answered: Allow once"} {
		if strings.Contains(out, s) {
			t.Errorf("an older turn shows %q:\n%s", s, out)
		}
	}
	if i, j := strings.Index(out, "first prompt"), strings.Index(out, "▸ 2 commands"); j < i {
		t.Errorf("the fold line is out of place:\n%s", out)
	}

	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	out = m.render()
	for _, s := range []string{"old thinking", "grep old", "old output", "old failure", "answered: Allow once", "more old thinking"} {
		if !strings.Contains(out, s) {
			t.Errorf("ctrl+o does not show %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "▸") {
		t.Errorf("ctrl+o still folds:\n%s", out)
	}
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if out := m.render(); strings.Contains(out, "old thinking") {
		t.Errorf("a second ctrl+o does not fold again:\n%s", out)
	}
}

// Without a prompt nothing folds; with one, the work before it folds and the
// turn it starts shows in full.
func TestTheLatestTurnShowsInFull(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 100
	m.tr.apply(acp.UpdateAgentThoughtText("before any prompt"))
	call(m, "c0", "true", "", acp.ToolCallStatusCompleted)
	if out := m.render(); !strings.Contains(out, "before any prompt") || strings.Contains(out, "▸") {
		t.Errorf("a conversation without a prompt folds:\n%s", out)
	}
	m.tr.add(entry{kind: kindUser, text: "only prompt"})
	m.tr.apply(acp.UpdateAgentThoughtText("thinking"))
	call(m, "c1", "ls", "file", acp.ToolCallStatusCompleted)
	out := m.render()
	if !strings.Contains(out, "thinking") || !strings.Contains(out, "ls") {
		t.Errorf("the latest turn is folded:\n%s", out)
	}
	if !strings.Contains(out, "▸ 1 command, 1 thought") {
		t.Errorf("the work before the first prompt is not folded:\n%s", out)
	}
}
