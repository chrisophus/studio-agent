package main

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// What a terminal with the kitty keyboard protocol sends for shift+enter
// reaches the model as the key "shift+enter"; a plain enter stays "enter".
func TestShiftEnterIsReadAsAKey(t *testing.T) {
	got := runSplit(t, []string{"\x1b[13;2u", "\r"})
	if got != "shift+enter enter" {
		t.Errorf("keys = %q, want %q", got, "shift+enter enter")
	}
}

// shift+enter (and alt+enter and ctrl+j, for terminals that do not report
// shift) adds a line to the message; enter sends it.
func TestShiftEnterAddsALineAndEnterSends(t *testing.T) {
	for name, nl := range map[string]string{
		"shift+enter": "\x1b[13;2u",
		"alt+enter":   "\x1b\r",
		"ctrl+j":      "\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fakellm.Step{Text: "got it"})
			r.waitFor(filepath.Base(r.cwd))
			r.type_("first")
			r.type_(nl)
			r.type_("second")
			r.waitFor("second")
			if n := r.llm.Requests(); n != 0 {
				t.Fatalf("%d requests before enter: %s sent the message", n, name)
			}
			r.type_("\r")
			r.waitFor("got it")
			if m := r.llm.Messages(0); !strings.Contains(m[len(m)-1], `first\nsecond`) {
				t.Errorf("sent %q, want the two lines", m[len(m)-1])
			}
		})
	}
}

// The model's own key handling, without a terminal.
func TestShiftEnterKeyInsertsNewline(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	keyRunes(m, "ab")
	m.key(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	keyRunes(m, "cd")
	if got := m.input.Value(); got != "ab\ncd" {
		t.Errorf("input = %q", got)
	}
}

// Pasted text goes into the input as one piece, newlines kept.
func TestPasteGoesIntoTheInput(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(tea.PasteMsg{Content: "one\ntwo\nthree"})
	if got := m.input.Value(); got != "one\ntwo\nthree" {
		t.Errorf("input = %q", got)
	}
}
