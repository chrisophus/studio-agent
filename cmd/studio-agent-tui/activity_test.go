package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// lineAboveStatus is the screen line just above the input: the activity line.
func lineAboveStatus(t *testing.T, m *model) string {
	t.Helper()
	lines := strings.Split(m.View().Content, "\n")
	for i, l := range lines {
		// the input sits between two rules: the line above the first is the activity line
		if i > 0 && strings.HasPrefix(strings.TrimSpace(stripANSI(l)), "───") {
			return stripANSI(lines[i-1])
		}
	}
	t.Fatalf("no input rule in the view:\n%s", m.View().Content)
	return ""
}

// A running turn says so on its own line above the status bar, as in Claude
// Code, not only inside the status bar; the status bar keeps a short word.
func TestWorkingHasItsOwnLine(t *testing.T) {
	m, _ := cfgRig(t, true)
	typeLine(m, "do the thing")
	m.busySince = time.Now().Add(-13 * time.Second)
	got := lineAboveStatus(t, m)
	if !strings.Contains(got, "Working… (13s · esc stops") {
		t.Errorf("line above status: %q", got)
	}
	if s := stripANSI(m.statusLine()); strings.Contains(s, "13s") || strings.Contains(s, "working") {
		t.Errorf("status: %q", s)
	}
}

// When the turn ends, the line says how long it took and when it ended.
func TestTheLineSaysHowLongTheTurnTook(t *testing.T) {
	m, _ := cfgRig(t, true)
	typeLine(m, "do the thing")
	m.busySince = time.Now().Add(-44 * time.Second)
	m.Update(turnDoneMsg{sid: m.sid})
	got := lineAboveStatus(t, m)
	want := "Worked for 44s · done " + time.Now().Format("3:04 PM")
	if !strings.Contains(got, want) {
		t.Errorf("line above status: %q, want %q", got, want)
	}
}

// Scrolled up while working, the line says both.
func TestWorkingAndScrolledUpSaysBoth(t *testing.T) {
	m, _ := cfgRig(t, true)
	for i := 0; i < 80; i++ {
		m.note("line")
	}
	typeLine(m, "do the thing")
	m.layout()
	m.vp.GotoTop()
	got := lineAboveStatus(t, m)
	if !strings.Contains(got, "Working…") || !strings.Contains(got, "more lines below") {
		t.Errorf("line above status: %q", got)
	}
}

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]")

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// A narrow window cuts the line short rather than letting it wrap and push
// the view past the window.
func TestTheLineFitsANarrowWindow(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	for i := 0; i < 80; i++ {
		m.note("line")
	}
	typeLine(m, "do the thing")
	m.busySince = time.Now().Add(-10 * time.Minute)
	m.layout()
	m.vp.GotoTop()
	if got := lipgloss.Width(m.activityLine()); got > 40 {
		t.Errorf("line is %d wide in a 40 window: %q", got, stripANSI(m.activityLine()))
	}
	if got := strings.Count(m.View().Content, "\n") + 1; got > 20 {
		t.Errorf("view is %d lines, window is 20", got)
	}
}
