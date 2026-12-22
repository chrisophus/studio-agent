package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

const bigOutput = `yes 'exploration output that is long enough to matter' | head -n 800`

const trimNoteText = "command results older than the last"

// trimSteps is n command turns, each with output of cmd, and a reply.
func trimSteps(n int, cmd string, u *fakellm.Usage) []fakellm.Step {
	var steps []fakellm.Step
	for i := 0; i < n; i++ {
		steps = append(steps, fakellm.Step{Commands: []string{cmd}, Usage: u})
	}
	return append(steps, fakellm.Step{Text: "Done.", Usage: u})
}

// trimRun runs a first prompt of nFirst commands of cmd (context in tokens
// afterwards), lets the cache go cold for ago, then runs a second prompt of
// three commands. It returns what the first prompt left in the fakes.
func trimRun(t *testing.T, cmd string, in int, ago time.Duration, p float64) (*fakellm.Model, *fakellm.Decisions, *Session) {
	t.Helper()
	u := &fakellm.Usage{In: in, Out: 20}
	if in == 0 {
		u = nil
	}
	steps := append(trimSteps(9, cmd, u), trimSteps(3, "echo more", u)...)
	f := fakellm.New(t, steps...)
	d := fakellm.NewDecisions(t, map[string]float64{trimName: p, "tests_unverified": 0, "partial_work": 0, "asks_user": 0})
	s, err := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "explore", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if n := trimCalls(d); n != 0 {
		t.Fatalf("%d trim questions during the first prompt (nothing was idle)", n)
	}
	s.Meta.LastCallAt = time.Now().Add(-ago)
	if _, err := s.Prompt(context.Background(), "now continue", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	return f, d, s
}

func trimCalls(d *fakellm.Decisions) int {
	_, names := d.Calls()
	n := 0
	for _, ns := range names {
		for _, name := range ns {
			if name == trimName {
				n++
			}
		}
	}
	return n
}

func notedRequests(f *fakellm.Model) int {
	n := 0
	for i := 0; i < f.Requests(); i++ {
		if strings.Contains(strings.Join(f.Messages(i), "\n"), trimNoteText) {
			n++
		}
	}
	return n
}

func trimEvents(t *testing.T, s *Session) []Event {
	t.Helper()
	var out []Event
	for _, e := range readEvents(t, s) {
		if e.Type == "trim_check" {
			out = append(out, e)
		}
	}
	return out
}

func TestColdCacheWithLargeOldResultsGetsTheTrimNoteOncePerTurn(t *testing.T) {
	f, d, s := trimRun(t, bigOutput, 40000, 10*time.Minute, 0.9)
	if n := trimCalls(d); n != 1 {
		t.Fatalf("%d trim questions, want 1 for the prompt", n)
	}
	if notedRequests(f) == 0 {
		t.Fatal("no request carries the trim note")
	}
	evs := trimEvents(t, s)
	if len(evs) != 1 {
		t.Fatalf("%d trim_check events, want 1", len(evs))
	}
	if !strings.Contains(strings.Join(f.Messages(f.Requests()-1), "\n"), "%) are command results") {
		t.Error("the note does not say the share of the context")
	}
}

func TestWarmCacheIsNotAsked(t *testing.T) {
	f, d, _ := trimRun(t, bigOutput, 40000, time.Minute, 0.9)
	if n := trimCalls(d); n != 0 {
		t.Errorf("%d trim questions with a warm cache", n)
	}
	if notedRequests(f) != 0 {
		t.Error("note sent with a warm cache")
	}
}

func TestLowProbabilityGetsNoTrimNote(t *testing.T) {
	f, d, s := trimRun(t, bigOutput, 40000, 10*time.Minute, 0.1)
	if trimCalls(d) == 0 {
		t.Fatal("never asked")
	}
	if notedRequests(f) != 0 {
		t.Fatal("note sent for a low probability")
	}
	if evs := trimEvents(t, s); len(evs) != 1 {
		t.Errorf("events: %+v", evs)
	}
}

func TestShortTranscriptIsNotAsked(t *testing.T) {
	_, d, _ := trimRun(t, bigOutput, 0, 10*time.Minute, 0.9)
	if n := trimCalls(d); n != 0 {
		t.Errorf("%d trim questions below the floor", n)
	}
}

func TestSmallOldResultsAreNotAsked(t *testing.T) {
	_, d, _ := trimRun(t, "echo hi", 40000, 10*time.Minute, 0.9)
	if n := trimCalls(d); n != 0 {
		t.Errorf("%d trim questions with nothing large to trim", n)
	}
}

func TestFailedTrimCheckIsLogged(t *testing.T) {
	u := &fakellm.Usage{In: 40000, Out: 20}
	f := fakellm.New(t, append(trimSteps(9, bigOutput, u), trimSteps(1, "echo more", u)...)...)
	d := fakellm.NewDecisions(t, map[string]float64{trimName: 0.9})
	s, err := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "explore", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	d.Fail(413)
	s.Meta.LastCallAt = time.Now().Add(-10 * time.Minute)
	if _, err := s.Prompt(context.Background(), "now continue", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	evs := trimEvents(t, s)
	if len(evs) != 1 || evs[0].Error == "" {
		t.Fatalf("events: %+v", evs)
	}
	if notedRequests(f) != 0 {
		t.Error("note sent after a failure")
	}
	ledger, _ := os.ReadFile(filepath.Join(s.Dir, "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"trim"`) || !strings.Contains(string(ledger), "413") {
		t.Errorf("failure not in the ledger: %s", ledger)
	}
}

func TestTrimWindowsCoverTheOldPartUnderTheCap(t *testing.T) {
	qs := []decide.Question{{Name: trimName, Ask: trimAsk}}
	var old []string
	for i := 0; i < 250; i++ {
		old = append(old, "OLD-"+itoa(i)+" "+strings.Repeat("x", 1500)+"\n\n")
	}
	latest := []string{"LATEST-1 " + strings.Repeat("y", 20000) + "\n\n", "LATEST-2\n\n"}
	inputs, skipped := trimWindows(old, latest, qs)
	if len(inputs) < 2 || skipped != 0 {
		t.Fatalf("%d windows, %d skipped", len(inputs), skipped)
	}
	all := strings.Join(inputs, "")
	for i := range old {
		if !strings.Contains(all, "OLD-"+itoa(i)+" ") {
			t.Fatalf("old entry %d is in no window", i)
		}
	}
	for i, in := range inputs {
		if len(in) > decide.InputBytes(qs) {
			t.Errorf("window %d is %d bytes, over %d", i, len(in), decide.InputBytes(qs))
		}
		if !strings.Contains(in, "LATEST-2") {
			t.Errorf("window %d lacks the latest turns", i)
		}
	}
}

func TestTrimWindowsAreCapped(t *testing.T) {
	qs := []decide.Question{{Name: trimName, Ask: trimAsk}}
	old := make([]string, 3000)
	for i := range old {
		old[i] = "OLD-" + itoa(i) + " " + strings.Repeat("x", 1500) + "\n\n"
	}
	inputs, skipped := trimWindows(old, nil, qs)
	if len(inputs) != trimMaxWindows || skipped == 0 {
		t.Fatalf("%d windows, %d skipped", len(inputs), skipped)
	}
	if !strings.Contains(inputs[len(inputs)-1], "OLD-2999 ") || strings.Contains(inputs[0], "OLD-0 ") {
		t.Error("the newest windows are not the ones kept")
	}
}
