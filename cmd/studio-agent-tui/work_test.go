package main

import (
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

func TestWorkText(t *testing.T) {
	for _, c := range []struct {
		secs, bytes int
		want        string
	}{
		{0, 0, "0s"},
		{13, 0, "13s"},
		{13, 1644, "13s · ↓ 411 tokens"},
		{13, 3, "13s"},
		{65, 40000, "1m 05s · ↓ 10.0k tokens"},
	} {
		if got := workText(time.Duration(c.secs)*time.Second, c.bytes); got != c.want {
			t.Errorf("workText(%ds, %d) = %q, want %q", c.secs, c.bytes, got, c.want)
		}
	}
}

// A running turn shows its time and the tokens streamed so far, counted from
// the reply and reasoning of the main session, and the line stops when it ends.
func TestStatusLineCountsTheStreamWhileWorking(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.busy, m.busySince = true, time.Now().Add(-13*time.Second)
	m.sid = "s1"
	m.Update(updateMsg{u: acp.UpdateAgentMessageText(strings.Repeat("a", 800)), sid: m.sid})
	m.Update(updateMsg{u: acp.UpdateAgentThoughtText(strings.Repeat("b", 844)), sid: m.sid})
	if s := m.activityText(); !strings.Contains(s, "Working… (13s · ↓ 411 tokens · esc stops") {
		t.Errorf("status: %q", s)
	}
	// A tick of an older turn does nothing; the current one keeps going.
	if _, cmd := m.Update(workTickMsg{gen: m.workGen + 1}); cmd != nil {
		t.Error("a stale tick should end its chain")
	}
	if _, cmd := m.Update(workTickMsg{gen: m.workGen}); cmd == nil {
		t.Error("the current tick should schedule the next")
	}
	m.busy = false
	if _, cmd := m.Update(workTickMsg{gen: m.workGen}); cmd != nil {
		t.Error("no tick after the turn ends")
	}
}

func TestSendingAPromptStartsTheReadout(t *testing.T) {
	m, _ := cfgRig(t, true)
	typeLine(m, "do the thing")
	if !m.busy || m.busySince.IsZero() || m.workGen == 0 {
		t.Fatalf("busy %v, since %v, gen %d", m.busy, m.busySince, m.workGen)
	}
	if s := m.activityText(); !strings.Contains(s, "Working… (0s · esc stops") {
		t.Errorf("status: %q", s)
	}
	gen := m.workGen
	typeLine(m, "and also this") // a steer must not restart the clock
	if m.workGen != gen {
		t.Errorf("a steer started a new readout: gen %d, was %d", m.workGen, gen)
	}
}
