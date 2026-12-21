package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A suggestion is the conversation's own request plus the instruction: it
// reads the cache the last call left and marks nothing new, and its cost goes
// to the ledger.
func TestSuggestReadsTheCache(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"},
		fakellm.Step{Text: "<suggestion>run the tests</suggestion>", Usage: &fakellm.Usage{CacheRead: 1000, In: 50, Out: 5}})
	s := newSession(t, f)
	if call, why := s.PrepareSuggest(); call != nil || why != "last prompt did not end with a reply" {
		t.Fatalf("before any prompt: %v %q", call, why)
	}
	for _, p := range []string{"a", "b"} {
		if _, err := s.Prompt(context.Background(), p, nil, Events{}); err != nil {
			t.Fatal(err)
		}
	}
	last := f.Requests() - 1
	call, why := s.PrepareSuggest()
	if call == nil {
		t.Fatalf("no suggestion: %s", why)
	}
	text, cost, err := call.Run(context.Background())
	if err != nil || text != "run the tests" || cost <= 0 {
		t.Fatalf("suggestion = %q, %v, %v", text, cost, err)
	}
	req := last + 1
	if f.System(req) != f.System(last) || f.Tools(req) != f.Tools(last) {
		t.Error("the suggestion must share system prompt and tools with the conversation")
	}
	msgs := f.Messages(req)
	if len(msgs) != len(f.Messages(last))+2 || !strings.Contains(msgs[len(msgs)-1], "SUGGESTION MODE") {
		t.Fatalf("messages: %v", msgs)
	}
	if n := strings.Count(f.Field(req, "messages"), "cache_control"); n != 1 || strings.Contains(msgs[len(msgs)-1], "cache_control") || strings.Contains(msgs[len(msgs)-2], "cache_control") {
		t.Errorf("want one mark, on the last call's prefix: %d", n)
	}
	if !strings.Contains(f.Field(req, "max_tokens"), "2048") {
		t.Errorf("max_tokens %s", f.Field(req, "max_tokens"))
	}
	var found bool
	for _, l := range ledgerLines(t, s) {
		found = found || l["kind"] == "suggest"
	}
	if !found {
		t.Error("no suggest line in the ledger")
	}
}

func TestSuggestSkips(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "a", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, why := s.PrepareSuggest(); why != "too early" {
		t.Errorf("after one reply: %q", why)
	}
	if _, err := s.Prompt(context.Background(), "b", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	s.Meta.LastCallAt = time.Now().Add(-3 * time.Hour)
	if _, why := s.PrepareSuggest(); why != "cache cold" {
		t.Errorf("cold: %q", why)
	}
	s.Meta.LastCallAt = time.Now()
	s.warmPrint = "changed"
	if _, why := s.PrepareSuggest(); why != "cache cold" {
		t.Errorf("history changed: %q", why)
	}
	off := false
	s.cfg.Suggest = &off
	if _, why := s.PrepareSuggest(); why != "off" {
		t.Errorf("off: %q", why)
	}
	// A cancelled prompt leaves no suggestion.
	s.cfg.Suggest = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = s.Prompt(ctx, "c", nil, Events{})
	if _, why := s.PrepareSuggest(); why != "last prompt did not end with a reply" {
		t.Errorf("after a cancel: %q", why)
	}
}

func TestSuggestionText(t *testing.T) {
	for in, want := range map[string]string{
		"run the tests":                        "run the tests",
		"<suggestion>commit this</suggestion>": "commit this",
		"Suggestion: push it":                  "push it",
		`"try it out"`:                         "try it out",
		"yes":                                  "yes",
		"/compact":                             "/compact",
		"":                                     "",
		"Nothing to suggest.":                  "",
		"silence":                              "",
		"fix":                                  "",
		"(no obvious next step)":               "",
		"Looks good, ship it":                  "",
		"I'll run the tests":                   "",
		"Let me check":                         "",
		"you should commit":                    "",
		"Run it. Then commit":                  "",
		"run **all** tests":                    "",
		"note: run it":                         "",
		"one two three four five six seven eight nine ten eleven twelve thirteen": "",
		"run the tests\nthen push": "",
	} {
		if got := suggestionText(in); got != want {
			t.Errorf("suggestionText(%q) = %q, want %q", in, got, want)
		}
	}
}
