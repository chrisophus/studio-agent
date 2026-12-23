package main

import (
	"context"
	"encoding/json"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// suggestMethod asks the agent for the message the user would likely type
// next; it answers {"text": ...}, empty when it has no good guess.
const suggestMethod = "_studio-agent/suggest"

// suggestBackoff is how many suggestions in a row may go unused before they
// are asked for only every other turn; using one asks every turn again.
const suggestBackoff = 5

// suggestState is the suggestion shown in the empty input, as in Claude Code:
// tab or → takes it, typing hides it until the input is empty again.
type suggestState struct {
	ok      bool // the agent offers suggestions
	text    string
	sid     acp.SessionId
	gen     int // which request is current; a newer one or a new turn drops older answers
	ignored int // shown and not used, in a row
	skip    bool
}

// suggestMsg is the agent's answer.
type suggestMsg struct {
	gen  int
	sid  acp.SessionId
	text string
}

// askSuggestion asks for a suggestion when a turn of the main session ended
// with the model's reply, the user is looking at it and nothing is typed.
func (m *model) askSuggestion(done turnDoneMsg) tea.Cmd {
	m.sugg.gen++
	if !m.sugg.ok || done.err != nil || done.resp.StopReason != acp.StopReasonEndTurn || m.viewing != nil || m.sid == "" || m.sess.working != "" || m.input.Value() != "" {
		return nil
	}
	if m.sugg.ignored >= suggestBackoff {
		m.sugg.skip = !m.sugg.skip
		if m.sugg.skip {
			return nil
		}
	}
	gen, sid, c := m.sugg.gen, m.sid, m.conn
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		raw, err := c.CallExtension(ctx, suggestMethod, map[string]any{"sessionId": sid})
		if err != nil {
			return nil
		}
		var r struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &r)
		return suggestMsg{gen: gen, sid: sid, text: r.Text}
	}
}

// showSuggestion puts an answer in the empty input, unless things moved on.
func (m *model) showSuggestion(msg suggestMsg) {
	if msg.gen != m.sugg.gen || msg.sid != m.sid || msg.text == "" || m.busy || m.viewing != nil || m.input.Value() != "" {
		return
	}
	m.sugg.text, m.sugg.sid = msg.text, msg.sid
	m.input.Placeholder = m.mainPlaceholder()
}

// acceptSuggestion fills the empty input with the suggestion on tab or →.
func (m *model) acceptSuggestion(key string) bool {
	if m.sugg.text == "" || m.sugg.sid != m.sid || m.input.Value() != "" || m.viewing != nil || (key != "tab" && key != "right") {
		return false
	}
	m.input.SetValue(m.sugg.text)
	m.input.CursorEnd()
	m.sugg.ignored, m.sugg.skip = 0, false
	m.sugg.text = ""
	m.input.Placeholder = m.mainPlaceholder()
	m.layout()
	return true
}

// dropSuggestion takes the suggestion away; unused counts it as ignored.
// Any answer still on its way is dropped too.
func (m *model) dropSuggestion(unused bool) {
	m.sugg.gen++
	if m.sugg.text == "" {
		return
	}
	if unused {
		m.sugg.ignored++
	}
	m.sugg.text = ""
	if m.viewing == nil {
		m.input.Placeholder = m.mainPlaceholder()
	}
}

// mainPlaceholder is the empty input's text for the main session: the
// suggestion when there is one.
func (m *model) mainPlaceholder() string {
	if m.sugg.text != "" && m.sugg.sid == m.sid {
		return m.sugg.text + "   (tab to use)"
	}
	return mainPlaceholder
}
