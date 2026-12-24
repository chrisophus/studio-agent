package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// The input is one row when empty and grows with what is typed, up to a limit;
// every typed line stays visible.
func TestInputGrowsWithTheText(t *testing.T) {
	m, _ := cfgRig(t, true)
	if h := m.input.Height(); h != 1 {
		t.Fatalf("empty input is %d rows, want 1", h)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("one")})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("two")})
	if h := m.input.Height(); h != 2 {
		t.Fatalf("two lines: input is %d rows, want 2", h)
	}
	v := stripANSI(m.View())
	if !strings.Contains(v, "one") || !strings.Contains(v, "two") {
		t.Errorf("a typed line is out of sight:\n%s", v)
	}
	// a long line wraps onto more rows
	m.input.SetValue(strings.Repeat("word ", 60))
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if h := m.input.Height(); h < 3 {
		t.Errorf("a wrapped line is %d rows, want 3 or more", h)
	}
	// the limit
	m.input.SetValue(strings.Repeat("l\n", 40))
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if h := m.input.Height(); h > maxInputRows {
		t.Errorf("input grew to %d rows, past %d", h, maxInputRows)
	}
	// sending empties it and it shrinks
	m.input.Reset()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m.input.Reset()
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if h := m.input.Height(); h != 1 {
		t.Errorf("emptied input is %d rows, want 1", h)
	}
}

func TestInputRows(t *testing.T) {
	for _, c := range []struct {
		text  string
		width int
		want  int
	}{
		{"", 10, 1}, {"abc", 10, 1}, {"a\nb\nc", 10, 3}, {"aaaa bbbb cccc", 10, 2},
		{strings.Repeat("x", 25), 10, 3}, {"a\n\nb", 10, 3},
	} {
		if got := inputRows(c.text, c.width); got != c.want {
			t.Errorf("inputRows(%q, %d) = %d, want %d", c.text, c.width, got, c.want)
		}
	}
}

// The cursor's line has no background: the default one hides the text on some
// dark themes.
func TestInputHasNoCursorLineBackground(t *testing.T) {
	m := newModel(nil, options{})
	if bg := m.input.FocusedStyle.CursorLine.GetBackground(); bg != (lipgloss.NoColor{}) {
		t.Errorf("cursor line background %v, want none", bg)
	}
}
