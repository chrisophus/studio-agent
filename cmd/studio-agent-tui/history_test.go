package main

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func press(m *model, t tea.KeyType) { m.key(tea.KeyMsg{Type: t}) }

func TestUpAndDownWalkSentMessages(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	for _, s := range []string{"one", "two", "three"} {
		m.hist.add(s)
	}
	m.input.SetValue("half typed")
	press(m, tea.KeyUp)
	press(m, tea.KeyUp)
	if got := m.input.Value(); got != "two" {
		t.Fatalf("two ups: %q", got)
	}
	press(m, tea.KeyUp)
	press(m, tea.KeyUp) // already at the oldest
	if got := m.input.Value(); got != "one" {
		t.Fatalf("oldest: %q", got)
	}
	press(m, tea.KeyDown)
	press(m, tea.KeyDown)
	press(m, tea.KeyDown)
	if got := m.input.Value(); got != "half typed" {
		t.Fatalf("down past the newest should restore the draft, got %q", got)
	}
}

func TestHistoryIsKeptBetweenRuns(t *testing.T) {
	f := filepath.Join(t.TempDir(), "d", "hist")
	a := newModel(nil, options{historyFile: f})
	a.hist.add("first\nsecond line")
	a.hist.add("again")
	a.hist.add("again") // a repeat is not stored twice
	b := newModel(nil, options{historyFile: f})
	if len(b.hist.sent) != 2 || b.hist.sent[0] != "first\nsecond line" {
		t.Fatalf("reloaded: %q", b.hist.sent)
	}
}

func TestDownFromEmptyInputOpensAgentsAndJobs(t *testing.T) {
	m, _ := subRig(t, true)
	m.running = []string{"job 3: sleep 99"}
	press(m, tea.KeyDown)
	if !m.agentsOpen {
		t.Fatal("down from an empty input should open the list")
	}
	v := m.View()
	for _, want := range []string{"agent 1", "agent 2", "job 3: sleep 99"} {
		if !strings.Contains(v, want) {
			t.Errorf("list lacks %q:\n%s", want, v)
		}
	}
	press(m, tea.KeyDown)
	press(m, tea.KeyDown)
	press(m, tea.KeyDown) // jobs cannot be chosen
	if m.agentsPick != 2 {
		t.Errorf("pick = %d, want 2 (the last agent)", m.agentsPick)
	}
	press(m, tea.KeyUp)
	press(m, tea.KeyUp)
	press(m, tea.KeyUp) // up from the top returns to the input
	if m.agentsOpen {
		t.Error("up from the top should close the list")
	}
	m.input.SetValue("typed")
	press(m, tea.KeyDown)
	if m.agentsOpen {
		t.Error("down in a non-empty input must not open the list")
	}
}

func TestOpenListReplacesJobAndAgentLines(t *testing.T) {
	m, _ := subRig(t, true)
	m.running = []string{"job 3: sleep 99"}
	press(m, tea.KeyDown)
	if n := strings.Count(m.View(), "job 3: sleep 99"); n != 1 {
		t.Fatalf("job shown %d times:\n%s", n, m.View())
	}
}

func TestUpWalksPastARecalledMultiLineEntry(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.hist.add("first\nsecond line")
	m.hist.add("next")
	press(m, tea.KeyUp)
	press(m, tea.KeyUp)
	if got := m.input.Value(); got != "first\nsecond line" {
		t.Fatalf("two ups: %q", got)
	}
	press(m, tea.KeyDown)
	if got := m.input.Value(); got != "next" {
		t.Fatalf("down: %q", got)
	}
}
