package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

// A resumed session's history arrives as a stream of updates before the
// session is ready. Drawing the conversation after each one makes the screen
// scroll through all of it, so nothing is drawn until it is all there.
func TestResumeReplayIsDrawnOnceAtTheEnd(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	for i := 0; i < 60; i++ {
		m.Update(updateMsg{u: acp.UpdateUserMessageText(fmt.Sprintf("question %d", i))})
		m.Update(updateMsg{u: acp.UpdateAgentMessageText(fmt.Sprintf("answer %d", i))})
	}
	if n := m.vp.TotalLineCount(); n > 1 {
		t.Errorf("the replay drew %d lines before the session was ready; it should draw none until then", n)
	}
	m.Update(connectedMsg{sid: "s"})
	if !strings.Contains(m.vp.View(), "answer 59") || !m.vp.AtBottom() {
		t.Errorf("after the replay the view should show the end of the conversation:\n%s", m.vp.View())
	}
	if m.vp.TotalLineCount() < 120 {
		t.Errorf("only %d lines after the replay, the history is missing", m.vp.TotalLineCount())
	}
}

func TestFailedPromptShowsOnlyTheRPCErrorMessage(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	m.Update(connectedMsg{sid: "s"})
	m.Update(turnDoneMsg{err: acp.NewRequestError(-32603, "ANTHROPIC_API_KEY is not set", map[string]any{"costUSD": 0, "tier": "strong"})})
	v := m.vp.View()
	if !strings.Contains(v, "error: ANTHROPIC_API_KEY is not set") {
		t.Errorf("message missing:\n%s", v)
	}
	if strings.Contains(v, `"code"`) || strings.Contains(v, `"data"`) {
		t.Errorf("raw JSON-RPC error shown:\n%s", v)
	}
	m.Update(turnDoneMsg{err: errors.New("broken pipe")})
	if !strings.Contains(m.vp.View(), "error: broken pipe") {
		t.Errorf("plain error changed:\n%s", m.vp.View())
	}
}

func TestFailedBackgroundShowsOnlyTheRPCErrorMessage(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	m.Update(connectedMsg{sid: "s"})
	m.Update(backgroundMsg{err: acp.NewRequestError(-32603, "no such session", map[string]any{"tier": "strong"})})
	v := m.vp.View()
	if !strings.Contains(v, "could not move to the background: no such session") {
		t.Errorf("message missing:\n%s", v)
	}
	if strings.Contains(v, `"code"`) || strings.Contains(v, `"data"`) {
		t.Errorf("raw JSON-RPC error shown:\n%s", v)
	}
}
