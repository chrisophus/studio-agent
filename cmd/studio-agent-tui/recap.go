package main

import (
	"context"
	"encoding/json"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// recapMethod asks the agent for a sentence or two on what the session is
// doing; "force" runs it with recaps off or the cache cold.
const recapMethod = "_studio-agent/recap"

// After Claude Code's session recap: when the person has been away for a
// while after a turn ended, a recap is asked for while the prompt cache is
// still warm, and shown when they come back. Away is the terminal without
// focus when it reports focus, else no keys pressed.
const (
	recapAfter = 3 * time.Minute   // away this long after a turn ends: ask
	recapUntil = 270 * time.Second // after the turn's end the cache may be cold: stop trying
	recapPoll  = 30 * time.Second
)

// recapNow is the clock, for tests.
var recapNow = time.Now

type recapState struct {
	ok        bool          // the agent offers recaps
	turnEnd   time.Time     // when the last turn of the main session ended
	sid       acp.SessionId // the session it ended in
	gen       int           // the current turn's ticks and answer; older ones are dropped
	lastInput time.Time
	focusSeen bool // the terminal reports focus
	blurred   time.Time
	asked     bool   // a recap was asked for since the turn ended
	text      string // a recap waiting for the person to come back
	shown     int
}

type (
	recapTickMsg struct{ gen int }
	recapMsg     struct {
		gen  int
		sid  acp.SessionId
		text string
		// skipped is why the agent made none (busy, too early, ...).
		skipped string
		force   bool
		err     error
	}
)

// recapTurnEnded starts the wait for the person to step away.
func (m *model) recapTurnEnded(done turnDoneMsg) tea.Cmd {
	m.rec.gen++
	m.rec.asked, m.rec.text = false, ""
	if !m.rec.ok || m.sid == "" || done.err != nil {
		return nil
	}
	m.rec.turnEnd, m.rec.sid = recapNow(), m.sid
	gen := m.rec.gen
	return tea.Tick(recapAfter, func(time.Time) tea.Msg { return recapTickMsg{gen} })
}

// awaySince is when the person left, never before the turn ended: the
// terminal lost focus, or, when it does not report focus, the last key. Zero
// means they are here.
func (m *model) awaySince() time.Time {
	away := m.rec.lastInput
	if m.rec.focusSeen {
		away = m.rec.blurred
		if away.IsZero() {
			return away
		}
	}
	if away.Before(m.rec.turnEnd) {
		away = m.rec.turnEnd
	}
	return away
}

// here is whether the person is known to be looking: the terminal has focus.
func (m *model) here() bool { return m.rec.focusSeen && m.rec.blurred.IsZero() }

// recapTick asks for the recap once the person has been away long enough,
// and looks again a little later while the cache may still be warm.
func (m *model) recapTick(msg recapTickMsg) tea.Cmd {
	if msg.gen != m.rec.gen || m.rec.asked || m.busy || m.sid != m.rec.sid {
		return nil
	}
	now := recapNow()
	if now.Sub(m.rec.turnEnd) > recapUntil {
		return nil
	}
	if away := m.awaySince(); !away.IsZero() && now.Sub(away) >= recapAfter {
		m.rec.asked = true
		return m.recapCmd(false)
	}
	gen := m.rec.gen
	return tea.Tick(recapPoll, func(time.Time) tea.Msg { return recapTickMsg{gen} })
}

func (m *model) recapCmd(force bool) tea.Cmd {
	gen, sid, c := m.rec.gen, m.sid, m.conn
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		raw, err := c.CallExtension(ctx, recapMethod, map[string]any{"sessionId": sid, "force": force})
		var r struct {
			Text    string `json:"text"`
			Skipped string `json:"skipped"`
		}
		if err == nil {
			_ = json.Unmarshal(raw, &r)
		}
		return recapMsg{gen: gen, sid: sid, text: r.Text, skipped: r.Skipped, force: force, err: err}
	}
}

// recapDone keeps the answer for the person's return, or shows it: at once
// when they asked or are already back.
func (m *model) recapDone(msg recapMsg) {
	if msg.force {
		switch {
		case msg.sid != m.sid:
			// asked in a session that is no longer on screen (/clear, a fork)
		case msg.err != nil:
			m.note("recap failed: " + errText(msg.err))
		case msg.text == "" && msg.skipped == "busy":
			m.note("no recap while the agent works; /recap again when the turn ends")
		case msg.text == "" && msg.skipped != "":
			m.note("no recap: " + msg.skipped)
		case msg.text == "":
			m.note("nothing to recap yet")
		default:
			m.showRecap(msg.text)
		}
		return
	}
	if msg.gen != m.rec.gen || msg.sid != m.sid || msg.text == "" || m.busy {
		return
	}
	if m.here() {
		m.showRecap(msg.text)
		return
	}
	m.rec.text = msg.text
}

// recapInput notes the person: a key, or the terminal's focus coming back.
// A recap kept for them is shown.
func (m *model) recapInput() {
	m.rec.lastInput = recapNow()
	if m.rec.text == "" || m.viewing != nil {
		return // kept until they are back on the main session
	}
	if m.sid == m.rec.sid {
		m.showRecap(m.rec.text)
	}
	m.rec.text = ""
}

func (m *model) recapFocus(focused bool) {
	m.rec.focusSeen = true
	if focused {
		m.rec.blurred = time.Time{}
		m.recapInput()
		return
	}
	m.rec.blurred = recapNow()
}

func (m *model) showRecap(text string) {
	m.rec.shown++
	if m.rec.shown == 1 {
		text += `  ("recap": false in the config turns these off)`
	}
	m.tr.add(entry{kind: kindNote, text: "recap: " + text})
	m.refresh()
	m.vp.GotoBottom()
}
