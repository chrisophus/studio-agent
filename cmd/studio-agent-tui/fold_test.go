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

// Finished commands and reasoning fold into a line, in the latest turn too;
// prompts, replies and notes stay; ctrl+o shows everything.
func TestFinishedWorkFolds(t *testing.T) {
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
		"a steer", "second reply", "▸ 1 command, 1 thought (ctrl+o shows them)",
		"▸ 2 commands (1 failed), 1 thought (ctrl+o shows them)", "▸ 1 thought (ctrl+o shows them)"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q:\n%s", s, out)
		}
	}
	for _, s := range []string{"old thinking", "grep old", "old output", "old failure", "answered: Allow once", "new thinking", "grep new", "new output"} {
		if strings.Contains(out, s) {
			t.Errorf("finished work shows %q:\n%s", s, out)
		}
	}
	if i, j := strings.Index(out, "first prompt"), strings.Index(out, "▸ 2 commands"); j < i {
		t.Errorf("the fold line is out of place:\n%s", out)
	}

	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	out = m.render()
	for _, s := range []string{"old thinking", "grep old", "old output", "old failure", "answered: Allow once", "more old thinking", "new thinking", "new output"} {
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

// While a turn works, the commands that run and the newest entry stay, and
// what ended before them folds without waiting for the next prompt.
func TestTheWorkUnderWayShows(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 100
	m.busy = true
	start := func(id, title string) {
		m.tr.apply(acp.StartToolCall(acp.ToolCallId(id), title, acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	}
	end := func(id string) {
		m.tr.apply(acp.UpdateToolCall(acp.ToolCallId(id), acp.WithUpdateStatus(acp.ToolCallStatusCompleted)))
	}
	check := func(when string, shown, hidden []string) {
		t.Helper()
		out := m.render()
		for _, s := range shown {
			if !strings.Contains(out, s) {
				t.Errorf("%s: missing %q:\n%s", when, s, out)
			}
		}
		for _, s := range hidden {
			if strings.Contains(out, s) {
				t.Errorf("%s: shows %q:\n%s", when, s, out)
			}
		}
	}
	m.tr.add(entry{kind: kindUser, text: "prompt"})
	m.tr.apply(acp.UpdateAgentThoughtText("thinking"))
	check("while it thinks", []string{"thinking"}, []string{"▸"})
	start("c1", "first-cmd")
	start("c2", "second-cmd")
	check("two run", []string{"▸ 1 thought", "first-cmd", "second-cmd"}, []string{"thinking"})
	end("c1")
	check("one ended", []string{"▸ 1 command, 1 thought", "second-cmd"}, []string{"first-cmd"})
	end("c2")
	m.tr.add(entry{kind: kindUser, text: "a steer", steer: true})
	check("the newest ended, a steer waits", []string{"▸ 1 command, 1 thought", "second-cmd", "a steer"}, nil)
	m.tr.apply(acp.UpdateAgentMessageText("reply"))
	check("it replies", []string{"▸ 2 commands, 1 thought", "reply"}, []string{"second-cmd"})
	start("c3", "last-cmd")
	end("c3")
	check("before the turn ends", []string{"last-cmd"}, nil)
	m.busy = false
	check("the turn ended", []string{"▸ 1 command (ctrl+o"}, []string{"last-cmd"})
}

// The output of a command the user ran with "!" stays until the next prompt.
func TestTheUsersOwnCommandStays(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 100
	m.tr.add(entry{kind: kindUser, text: "!ls"})
	call(m, "c1", "ls", "own output", acp.ToolCallStatusCompleted)
	if out := m.render(); !strings.Contains(out, "own output") {
		t.Errorf("the user's own command is folded:\n%s", out)
	}
	m.tr.add(entry{kind: kindUser, text: "a prompt"})
	if out := m.render(); strings.Contains(out, "own output") || !strings.Contains(out, "▸ 1 command") {
		t.Errorf("the user's own command is not folded after the next prompt:\n%s", out)
	}
}
