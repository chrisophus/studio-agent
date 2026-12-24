package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func suggestOn(c *config.Config) { c.Suggest = nil }

// After the second reply the empty input shows the agent's guess at the next
// message; tab puts it in the input and enter sends it.
func TestSuggestionShowsAndTabTakesIt(t *testing.T) {
	r := newRigTuned(t, t.TempDir(), options{}, suggestOn,
		fakellm.Step{Text: "first answer"}, fakellm.Step{Text: "second answer"},
		fakellm.Step{Text: "run the tests"}, fakellm.Step{Text: "tests pass"}, fakellm.Step{Text: "no"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("one\r")
	r.waitFor("first answer")
	time.Sleep(200 * time.Millisecond)
	if r.llm.Requests() != 1 {
		t.Fatalf("%d requests after one reply, want no suggestion yet", r.llm.Requests())
	}
	r.type_("two\r")
	r.waitFor("second answer")
	r.waitFor("run the tests   (tab to use)")
	r.type_("\t")
	r.waitFor("run the tests")
	r.type_("\r")
	r.waitFor("tests pass")
	if m := r.llm.Messages(3); !strings.Contains(m[len(m)-1], "run the tests") {
		t.Errorf("sent %v", m[len(m)-1])
	}
}

func keyRunes(m *model, s string) {
	m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

func suggModel() *model {
	m := newModel(nil, options{})
	m.sid = "s"
	m.sugg.gen = 1
	m.showSuggestion(suggestMsg{gen: 1, sid: "s", text: "commit this"})
	return m
}

// Typing hides the suggestion; emptying the input brings it back and tab takes it.
func TestSuggestionComesBackWhenTypingIsDeleted(t *testing.T) {
	m := suggModel()
	if !strings.Contains(m.input.Placeholder, "commit this") {
		t.Fatalf("placeholder %q", m.input.Placeholder)
	}
	keyRunes(m, "ab")
	m.key(tea.KeyMsg{Type: tea.KeyBackspace})
	m.key(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.input.Value() != "" || m.sugg.text != "commit this" || m.sugg.ignored != 0 || !strings.Contains(m.input.Placeholder, "commit this   (tab to use)") {
		t.Fatalf("after deleting: %+v %q", m.sugg, m.input.Placeholder)
	}
	m.key(tea.KeyMsg{Type: tea.KeyTab})
	if m.input.Value() != "commit this" {
		t.Errorf("tab filled %q", m.input.Value())
	}
}

// Sending something else counts the suggestion as ignored and drops it.
func TestSendingOverSuggestionDropsIt(t *testing.T) {
	m := suggModel()
	keyRunes(m, "other")
	if m.sugg.text == "" || m.sugg.ignored != 0 {
		t.Fatalf("typing changed it: %+v", m.sugg)
	}
	m.send("other")
	if m.sugg.text != "" || m.sugg.ignored != 1 {
		t.Errorf("after send: %+v", m.sugg)
	}
	m.input.Reset()
	if strings.Contains(m.input.Placeholder, "commit this") {
		t.Errorf("placeholder %q", m.input.Placeholder)
	}
}

// A turn the person did not send drops the suggestion without counting it.
func TestUnpromptedTurnDropsSuggestion(t *testing.T) {
	m := suggModel()
	keyRunes(m, "x")
	m.Update(wokenMsg{sid: "s", running: true})
	m.input.Reset()
	if m.sugg.text != "" || m.sugg.ignored != 0 || strings.Contains(m.input.Placeholder, "commit this") {
		t.Errorf("after turn: %+v %q", m.sugg, m.input.Placeholder)
	}
	// An answer for an older request is not shown.
	m.showSuggestion(suggestMsg{gen: 1, sid: "s", text: "late"})
	if m.sugg.text != "" {
		t.Errorf("a stale answer was shown")
	}
}

// A new session (/clear) drops the old session's suggestion without counting it.
func TestClearDropsSuggestion(t *testing.T) {
	m := suggModel()
	m.Update(clearMsg{old: "s", sid: "s2"})
	if m.sugg.text != "" || m.sugg.ignored != 0 || strings.Contains(m.input.Placeholder, "commit this") {
		t.Errorf("after clear: %+v %q", m.sugg, m.input.Placeholder)
	}
	if m.acceptSuggestion("tab") {
		t.Errorf("tab took a stale suggestion")
	}
}
