package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

const bigOutput = `yes 'exploration output that is long enough to matter' | head -n 800`

// trimSteps is n command turns, each with output of bigOutput, and a reply.
func trimSteps(n int, cmd string, u *fakellm.Usage) []fakellm.Step {
	var steps []fakellm.Step
	for i := 0; i < n; i++ {
		steps = append(steps, fakellm.Step{Commands: []string{cmd}, Usage: u})
	}
	return append(steps, fakellm.Step{Text: "Done.", Usage: u})
}

func trimRun(t *testing.T, steps []fakellm.Step, p float64) (*fakellm.Model, *fakellm.Decisions, *Session) {
	t.Helper()
	f := fakellm.New(t, steps...)
	d := fakellm.NewDecisions(t, map[string]float64{trimName: p, "tests_unverified": 0, "partial_work": 0, "asks_user": 0})
	s, err := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "explore", nil, Events{}); err != nil {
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

func TestLargeOldResultsGetTheTrimNote(t *testing.T) {
	f, d, s := trimRun(t, trimSteps(9, bigOutput, &fakellm.Usage{In: 40000, Out: 20}), 0.9)
	if n := trimCalls(d); n != 1 {
		t.Fatalf("%d trim questions, want 1 (rate limited after the note)", n)
	}
	noted := 0
	for i := 0; i < f.Requests(); i++ {
		if strings.Contains(strings.Join(f.Messages(i), "\n"), "command results older than the last") {
			noted++
		}
	}
	if noted == 0 {
		t.Fatal("no request carries the trim note")
	}
	if !strings.Contains(types(readEvents(t, s)), "trim_check") {
		t.Error("no trim_check event")
	}
}

func TestLowProbabilityGetsNoTrimNote(t *testing.T) {
	f, d, _ := trimRun(t, trimSteps(9, bigOutput, &fakellm.Usage{In: 40000, Out: 20}), 0.1)
	if trimCalls(d) == 0 {
		t.Fatal("never asked")
	}
	for i := 0; i < f.Requests(); i++ {
		if strings.Contains(strings.Join(f.Messages(i), "\n"), "command results older than the last") {
			t.Fatal("note sent for a low probability")
		}
	}
}

func TestShortTranscriptIsNotAsked(t *testing.T) {
	_, d, _ := trimRun(t, trimSteps(9, bigOutput, nil), 0.9)
	if n := trimCalls(d); n != 0 {
		t.Errorf("%d trim questions below the floor", n)
	}
}

func TestSmallOldResultsAreNotAsked(t *testing.T) {
	_, d, _ := trimRun(t, trimSteps(9, "echo hi", &fakellm.Usage{In: 40000, Out: 20}), 0.9)
	if n := trimCalls(d); n != 0 {
		t.Errorf("%d trim questions with nothing large to trim", n)
	}
}

func TestTrimIsAskedAgainWhenTheContextGrowsAfterADrop(t *testing.T) {
	var steps []fakellm.Step
	add := func(in, n int) {
		for i := 0; i < n; i++ {
			steps = append(steps, fakellm.Step{Commands: []string{bigOutput}, Usage: &fakellm.Usage{In: in, Out: 20}})
		}
	}
	add(90000, 8)
	for in := 35000; in <= 60000; in += 5000 {
		add(in, 1)
	}
	add(65000, 4)
	steps = append(steps, fakellm.Step{Text: "Done.", Usage: &fakellm.Usage{In: 65000, Out: 20}})
	_, d, _ := trimRun(t, steps, 0.9)
	if n := trimCalls(d); n < 2 {
		t.Fatalf("%d trim questions, want a second after the context dropped and grew again", n)
	}
}
