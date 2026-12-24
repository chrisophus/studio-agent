package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The person steps away after a turn: the recap is asked for once they have
// been gone 3 minutes, kept, and shown with the first key when they return.
func TestRecapAskedWhenAwayAndShownOnReturn(t *testing.T) {
	now := time.Now()
	recapNow = func() time.Time { return now }
	t.Cleanup(func() { recapNow = time.Now })
	m := newModel(nil, options{})
	m.sid, m.rec.ok = "s", true
	m.recapInput() // the enter that sent the prompt
	if m.recapTurnEnded(turnDoneMsg{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}}) == nil {
		t.Fatal("no tick after the turn")
	}
	gen := m.rec.gen
	now = now.Add(time.Minute)
	m.recapInput() // still here a minute later
	now = now.Add(recapAfter - time.Second)
	if cmd := m.recapTick(recapTickMsg{gen}); cmd == nil || m.rec.asked {
		t.Fatalf("asked too soon (asked %v)", m.rec.asked)
	}
	now = now.Add(2 * time.Second)
	if cmd := m.recapTick(recapTickMsg{gen}); cmd == nil || !m.rec.asked {
		t.Fatal("not asked after 3 minutes away")
	}
	m.recapDone(recapMsg{gen: gen, sid: "s", text: "Building recaps; next, test them."})
	if strings.Contains(notes(m), "recap:") {
		t.Fatal("shown while away")
	}
	m.recapInput()
	if !strings.Contains(notes(m), "recap: Building recaps; next, test them.") {
		t.Fatal("not shown on return")
	}
	m.recapInput()
	if n := strings.Count(notes(m), "recap:"); n != 1 {
		t.Errorf("shown %d times", n)
	}
}

// With focus reports, a focused terminal is someone looking: no recap. Away is
// the terminal without focus; focus coming back shows the recap.
func TestRecapFollowsFocus(t *testing.T) {
	now := time.Now()
	recapNow = func() time.Time { return now }
	t.Cleanup(func() { recapNow = time.Now })
	m := newModel(nil, options{})
	m.sid, m.rec.ok = "s", true
	m.recapFocus(true)
	m.recapTurnEnded(turnDoneMsg{})
	gen := m.rec.gen
	now = now.Add(recapAfter + time.Second)
	m.recapTick(recapTickMsg{gen})
	if m.rec.asked {
		t.Fatal("asked while the terminal has focus")
	}
	// Back to the turn's end: the person leaves a minute after it.
	now = m.rec.turnEnd.Add(time.Minute)
	m.recapFocus(false)
	now = now.Add(recapAfter - time.Second)
	m.recapTick(recapTickMsg{gen})
	if m.rec.asked {
		t.Fatal("asked too soon after losing focus")
	}
	now = now.Add(2 * time.Second)
	if m.recapTick(recapTickMsg{gen}); !m.rec.asked {
		t.Fatal("not asked 3 minutes after losing focus")
	}
	m.recapDone(recapMsg{gen: gen, sid: "s", text: "the recap"})
	if strings.Contains(notes(m), "recap:") {
		t.Fatal("shown while away")
	}
	m.recapFocus(true)
	if !strings.Contains(notes(m), "recap: the recap") {
		t.Fatal("not shown when focus came back")
	}
	// Too long after the turn the cache may be cold: no more asking.
	m.rec.asked = false
	m.recapFocus(false)
	now = m.rec.turnEnd.Add(recapUntil + time.Second)
	if cmd := m.recapTick(recapTickMsg{gen}); cmd != nil || m.rec.asked {
		t.Fatal("asked with the cache likely cold")
	}
}

// /recap asks with force and shows the answer at once.
func TestRecapCommand(t *testing.T) {
	r := newRig(t, fakellm.Step{Text: "first answer"}, fakellm.Step{Text: "Testing the recap command; next, ship it."})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("hi\r")
	r.waitForAfter("first answer", "· done ") // the turn has ended: a recap while it runs is refused as busy
	r.type_("/recap\r")
	r.waitFor("recap: Testing the recap command; next, ship it.")
}

func notes(m *model) string {
	var b strings.Builder
	for _, e := range m.tr.entries {
		if e.kind == kindNote {
			b.WriteString(e.text + "\n")
		}
	}
	return b.String()
}

// /recap says why there is none, shows nothing for a session no longer on
// screen, and a kept recap waits while a sub-agent is on screen.
func TestRecapSkipsAndSubAgentView(t *testing.T) {
	m := newModel(nil, options{})
	m.sid, m.rec.ok = "s", true
	m.recapDone(recapMsg{sid: "s", skipped: "busy", force: true})
	if !strings.Contains(notes(m), "no recap while the agent works") {
		t.Errorf("busy: %s", notes(m))
	}
	m.recapDone(recapMsg{sid: "s", skipped: "too early", force: true})
	if !strings.Contains(notes(m), "no recap: too early") {
		t.Errorf("too early: %s", notes(m))
	}
	m.recapDone(recapMsg{sid: "old", text: "the old session's work", force: true})
	if strings.Contains(notes(m), "old session") {
		t.Error("a recap of a session no longer on screen was shown")
	}
	m.rec.sid, m.rec.text = "s", "Kept for later."
	m.viewing = &sub{n: 1, id: "a1"}
	m.recapInput()
	if m.rec.text == "" || strings.Contains(notes(m), "Kept for later.") {
		t.Fatal("the kept recap was lost or shown over a sub-agent")
	}
	m.viewing = nil
	m.recapInput()
	if !strings.Contains(notes(m), "recap: Kept for later.") {
		t.Errorf("not shown back on main: %s", notes(m))
	}
}
