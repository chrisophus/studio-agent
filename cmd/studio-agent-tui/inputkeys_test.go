package main

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func pastedBlock(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "pasted line %d\n", i)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// A pasted block taller than the input shows its end, where the cursor is,
// not blank rows or its top.
func TestPastedBlockShowsWhereTheCursorIs(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(tea.PasteMsg{Content: pastedBlock(15)})
	view := stripANSI(m.View().Content)
	if m.input.Height() != 10 {
		t.Fatalf("input is %d rows, want 10", m.input.Height())
	}
	if !strings.Contains(view, "pasted line 15") || strings.Contains(view, "pasted line 5\n") {
		t.Errorf("the input does not show the end of the paste:\n%s", view)
	}
}

func typed(m *model, keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		m.Update(k)
	}
}

var (
	ctrlU   = tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
	ctrlK   = tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}
	home    = tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}
	arrowUp = tea.KeyPressMsg{Code: tea.KeyUp}
)

// ctrl-u deletes to the start of the line and, pressed again there, the line
// break: it edits the input instead of scrolling the conversation.
func TestCtrlUDeletesToLineStartThenTheLineBreak(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(tea.PasteMsg{Content: "one\ntwo\nthree"})
	typed(m, ctrlU)
	if got := m.input.Value(); got != "one\ntwo\n" {
		t.Fatalf("after one ctrl-u: %q", got)
	}
	typed(m, ctrlU, ctrlU, ctrlU, ctrlU)
	if got := m.input.Value(); got != "" {
		t.Errorf("after five ctrl-u: %q", got)
	}
}

// ctrl-k deletes to the end of the line and, pressed again there, the line
// break.
func TestCtrlKDeletesToLineEndThenTheLineBreak(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(tea.PasteMsg{Content: "one\ntwo\nthree"})
	typed(m, arrowUp, arrowUp, home)
	typed(m, ctrlK)
	if got := m.input.Value(); got != "\ntwo\nthree" {
		t.Fatalf("after one ctrl-k: %q", got)
	}
	typed(m, ctrlK, ctrlK, ctrlK, ctrlK)
	if got := m.input.Value(); got != "" {
		t.Errorf("after five ctrl-k: %q", got)
	}
}
