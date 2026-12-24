package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

const autoSubNoteText = "hand it to a sub-agent on the cheap tier"

func autoSubDecisions(t *testing.T, p float64) *fakellm.Decisions {
	t.Helper()
	return fakellm.NewDecisions(t, map[string]float64{autoSubName: p, "tests_unverified": 0, "partial_work": 0, "asks_user": 0})
}

func autoSubRun(t *testing.T, on bool, p float64, steps int) (*fakellm.Model, *fakellm.Decisions, *Session) {
	t.Helper()
	var script []fakellm.Step
	for i := 0; i < steps; i++ {
		script = append(script, fakellm.Step{Commands: []string{"echo poll"}})
	}
	script = append(script, fakellm.Step{Text: "Done."})
	f := fakellm.New(t, script...)
	d := autoSubDecisions(t, p)
	cfg := guidedConfig(t, f, nil, d)
	cfg.AutoSub = on
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "watch CI until it is green", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	return f, d, s
}

func autoSubCalls(d *fakellm.Decisions) int {
	_, names := d.Calls()
	n := 0
	for _, ns := range names {
		for _, name := range ns {
			if name == autoSubName {
				n++
			}
		}
	}
	return n
}

func noted(f *fakellm.Model) int {
	n := 0
	for i := 0; i < f.Requests(); i++ {
		if strings.Contains(strings.Join(f.Messages(i), "\n"), autoSubNoteText) {
			n++
		}
	}
	return n
}

func TestAutoSubSuggestsTheCheapTierOnceAfterTheSecondCall(t *testing.T) {
	f, d, s := autoSubRun(t, true, 0.9, 4)
	if n := autoSubCalls(d); n != 1 {
		t.Fatalf("%d hand-off questions, want 1 per prompt", n)
	}
	// The note rides on the results of call 2, so requests 3 to 5 carry it.
	if n := noted(f); n != 3 {
		t.Errorf("%d requests carry the note, want 3", n)
	}
	if !strings.Contains(strings.Join(f.Messages(f.Requests()-1), "\n"), "studio-agent sub -tier cheap") {
		t.Error("the note does not name the cheap tier")
	}
	var found bool
	for _, e := range readEvents(t, s) {
		if e.Type == "autosub_check" {
			found = true
			if !e.Flagged || e.P < 0.9 {
				t.Errorf("autosub_check %+v", e)
			}
		}
	}
	if !found {
		t.Error("no autosub_check event")
	}
}

func TestAutoSubIsOffByDefaultAndForShortPromptsAndLowP(t *testing.T) {
	for name, c := range map[string]struct {
		on    bool
		p     float64
		steps int
		asked int
	}{
		"off":   {false, 0.9, 4, 0},
		"low p": {true, 0.1, 4, 1},
		"short": {true, 0.9, 1, 0},
	} {
		f, d, _ := autoSubRun(t, c.on, c.p, c.steps)
		if n := autoSubCalls(d); n != c.asked {
			t.Errorf("%s: %d questions, want %d", name, n, c.asked)
		}
		if noted(f) != 0 {
			t.Errorf("%s: the note was sent", name)
		}
	}
}

func TestSubEndLogsWhatTheHandOffSaved(t *testing.T) {
	strong := fakellm.New(t)
	medium := fakellm.New(t, fakellm.Step{Text: "found it", Usage: &fakellm.Usage{In: 1000, Out: 100}})
	cfg := guidedConfig(t, strong, medium, nil)
	parent, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	parent.autoSubOffered.Store(true)
	if _, err := helperSub(context.Background(), cfg, parent.Dir, HelperRequest{Kind: "sub", Text: "look", Cwd: t.TempDir()}, parent); err != nil {
		t.Fatal(err)
	}
	var end *Event
	for _, e := range readEvents(t, parent) {
		if e.Type == "sub_end" {
			end = &e
		}
	}
	if end == nil {
		t.Fatal("no sub_end event")
	}
	// Opus 5.5 costs twice what Sonnet 5.5 does.
	if !end.Suggested || end.Cost <= 0 || end.MainCost < 1.9*end.Cost || end.Saved < 0.9*end.Cost {
		t.Errorf("sub_end %+v: want the saving about equal to the sub's cost", *end)
	}
}

// The check finds the prompt's first message by content: when earlier messages
// were dropped after the prompt began (a compaction or an adopted edit), the
// decision model still reads this prompt, from its text on, and not what came
// before it.
func TestAutoSubReadsFromThePromptEvenWhenEarlierMessagesWereDropped(t *testing.T) {
	f := fakellm.New(t)
	d := autoSubDecisions(t, 0.9)
	cfg := guidedConfig(t, f, nil, d)
	cfg.AutoSub = true
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	prompt := s.client.UserMessage("PROMPT-TEXT watch CI", nil)
	// At prompt start the prompt sat at index 3; two earlier messages are gone.
	s.messages = append(s.messages,
		s.client.UserMessage("EARLIER-ONE", nil),
		prompt,
		s.client.UserMessage("FIRST-COMMAND-RESULT", nil))
	s.checkAutoSub(context.Background(), autoSubAfter, prompt)
	inputs, _ := d.Calls()
	if len(inputs) != 1 {
		t.Fatalf("%d questions, want 1", len(inputs))
	}
	in := inputs[0]
	if !strings.Contains(in, "PROMPT-TEXT") || !strings.Contains(in, "FIRST-COMMAND-RESULT") || strings.Contains(in, "EARLIER-ONE") {
		t.Errorf("the decision model was given %q: want this prompt's text and first result, not earlier messages", in)
	}
}
