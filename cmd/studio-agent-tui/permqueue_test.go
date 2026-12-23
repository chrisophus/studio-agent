package main

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	tea "github.com/charmbracelet/bubbletea"
)

func askRig(t *testing.T) *model {
	t.Helper()
	m := newModel(nil, options{})
	m.connecting, m.sid = false, "main"
	m.busy = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m
}

func ask(m *model, sid, title string) chan acp.RequestPermissionResponse {
	reply := make(chan acp.RequestPermissionResponse, 1)
	m.Update(permMsg{req: acp.RequestPermissionRequest{
		SessionId: acp.SessionId(sid),
		ToolCall:  acp.ToolCallUpdate{Title: acp.PatchSet(title)},
		Options: []acp.PermissionOption{
			{OptionId: "yes", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
			{OptionId: "no", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
		},
	}, reply: reply})
	return reply
}

func answered(c chan acp.RequestPermissionResponse) string {
	select {
	case r := <-c:
		if r.Outcome.Selected != nil {
			return string(r.Outcome.Selected.OptionId)
		}
		return "cancelled"
	default:
		return ""
	}
}

// Two commands flagged in one reply ask one after the other: the second
// question waits for the first answer and then gets its own.
func TestASecondQuestionWaitsForTheFirstAnswer(t *testing.T) {
	m := askRig(t)
	first, second := ask(m, "main", "rm -r a"), ask(m, "main", "rm -r b")
	if v := m.permView(); !strings.Contains(v, "rm -r a") || strings.Contains(v, "rm -r b") || !strings.Contains(v, "1 more to answer") {
		t.Fatalf("the first question is not the one shown:\n%s", v)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if answered(first) != "yes" || answered(second) != "" {
		t.Fatal("the first answer did not go to the first question only")
	}
	if m.perm == nil || !strings.Contains(m.permView(), "rm -r b") || strings.Contains(m.permView(), "more to answer") {
		t.Fatalf("the second question is not shown after the first answer: %+v", m.perm)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if answered(second) != "no" || m.perm != nil {
		t.Fatal("the second question did not get its own answer")
	}
}

// A fork's turn is its own: the end of the main session's turn drops the
// main session's questions and keeps the fork's, and the other way round.
func TestAForksQuestionOutlivesTheMainTurn(t *testing.T) {
	m := askRig(t)
	m.parents = append(m.parents, &parked{sid: "fork", busy: true})
	ask(m, "main", "rm -r a")
	fork := ask(m, "fork", "rm -r f")
	ask(m, "main", "rm -r b")
	m.Update(turnDoneMsg{})
	if m.perm == nil || m.perm.req.SessionId != "fork" || len(m.permWait) != 0 {
		t.Fatalf("after the main turn: shown %+v, waiting %d", m.perm, len(m.permWait))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if answered(fork) != "yes" {
		t.Fatal("the fork's question was not answered")
	}

	m.busy = true
	ask(m, "fork", "rm -r f2")
	main := ask(m, "main", "rm -r c")
	m.Update(turnDoneMsg{sid: "fork"})
	if m.perm == nil || m.perm.req.SessionId != "main" {
		t.Fatalf("after the fork's turn the main question is not shown: %+v", m.perm)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if answered(main) != "yes" {
		t.Fatal("the main question was not answered")
	}
}

// When the agent is gone nobody waits on any answer.
func TestAgentGoneDropsEveryQuestion(t *testing.T) {
	m := askRig(t)
	ask(m, "main", "rm -r a")
	ask(m, "main", "rm -r b")
	m.Update(agentGoneMsg{})
	if m.perm != nil || len(m.permWait) != 0 {
		t.Fatalf("questions left: %+v, %d", m.perm, len(m.permWait))
	}
}

// With a shared agent another client may answer a question first: this one's
// question goes away, shown or waiting, and the next is asked.
func TestAQuestionAnsweredElsewhereGoesAway(t *testing.T) {
	m := askRig(t)
	askCall := func(title, call string) chan acp.RequestPermissionResponse {
		reply := make(chan acp.RequestPermissionResponse, 1)
		m.Update(permMsg{req: acp.RequestPermissionRequest{
			SessionId: "main",
			ToolCall:  acp.ToolCallUpdate{Title: acp.PatchSet(title), ToolCallId: acp.ToolCallId(call)},
			Options:   []acp.PermissionOption{{OptionId: "yes", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}},
		}, reply: reply})
		return reply
	}
	first, second := askCall("rm -r a", "c1"), askCall("rm -r b", "c2")
	m.Update(permAnsweredMsg{sid: "main", call: "c1"})
	if answered(first) != "cancelled" {
		t.Fatal("the question answered elsewhere was left waiting")
	}
	if m.perm == nil || !strings.Contains(m.permView(), "rm -r b") || answered(second) != "" {
		t.Fatalf("the next question is not shown: %+v", m.perm)
	}
	noted := false
	for _, e := range m.tr.entries {
		noted = noted || strings.Contains(e.text, "answered in another client")
	}
	if !noted {
		t.Error("nothing says the question was answered elsewhere")
	}
	m.Update(permAnsweredMsg{sid: "main", call: "c2"})
	if m.perm != nil || answered(second) != "cancelled" {
		t.Fatal("the last question stayed")
	}
}

// Enter allows once, but not in the moment the question comes up: that
// enter was meant for the message being typed.
func TestEnterAllowsOnceAfterAMoment(t *testing.T) {
	m := askRig(t)
	reply := ask(m, "main", "rm -r a")
	if !strings.Contains(m.permView(), "Allow (enter)") {
		t.Errorf("the box does not say enter allows:\n%s", m.permView())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := answered(reply); got != "" || m.perm == nil {
		t.Fatalf("an enter right away answered %q", got)
	}
	// Typing on after the question came up starts the wait again.
	m.perm.shown = m.perm.shown.Add(-permEnterDelay)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := answered(reply); got != "" || m.perm == nil {
		t.Fatalf("an enter right after typing answered %q", got)
	}
	m.perm.shown = m.perm.shown.Add(-permEnterDelay)
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := answered(reply); got != "yes" || m.perm != nil {
		t.Fatalf("enter answered %q; question still shown: %v", got, m.perm != nil)
	}
}
