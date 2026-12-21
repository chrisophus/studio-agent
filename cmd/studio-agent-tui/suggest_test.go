package main

import (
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
	r.waitFor("ready")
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

// Typing drops the suggestion.
func TestTypingDropsSuggestion(t *testing.T) {
	m := newModel(nil, options{})
	m.sid = "s"
	m.sugg.gen = 1
	m.showSuggestion(suggestMsg{gen: 1, sid: "s", text: "commit this"})
	if !strings.Contains(m.input.Placeholder, "commit this") {
		t.Fatalf("placeholder %q", m.input.Placeholder)
	}
	m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.sugg.text != "" || m.sugg.ignored != 1 || m.input.Placeholder != mainPlaceholder {
		t.Errorf("after typing: %+v %q", m.sugg, m.input.Placeholder)
	}
	// An answer for an older request is not shown.
	m.input.Reset()
	m.showSuggestion(suggestMsg{gen: 1, sid: "s", text: "late"})
	if m.sugg.text != "" {
		t.Errorf("a stale answer was shown")
	}
}
