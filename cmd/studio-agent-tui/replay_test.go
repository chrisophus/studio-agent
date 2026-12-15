package main

import (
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
		m.Update(updateMsg{acp.UpdateUserMessageText(fmt.Sprintf("question %d", i))})
		m.Update(updateMsg{acp.UpdateAgentMessageText(fmt.Sprintf("answer %d", i))})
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
