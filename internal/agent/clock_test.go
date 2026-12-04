package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func TestClockCountsDownAndNotesOnce(t *testing.T) {
	t0 := time.Now()
	c := clock{start: t0, deadline: t0.Add(30 * time.Minute)}
	for _, tc := range []struct {
		at   time.Duration
		want string
		note bool
	}{
		{0, " | 30 min left", false},
		{10*time.Minute + time.Second, " | 20 min left", false},
		{23 * time.Minute, " | 7 min left", false},
		// 20% of 30 minutes is 6.
		{24*time.Minute + 30*time.Second, " | 6 min left", true},
		{25 * time.Minute, " | 5 min left", false},
		{31 * time.Minute, " | 0 min left", false},
	} {
		now := t0.Add(tc.at)
		if got := c.field(now); got != tc.want {
			t.Errorf("at %s: field %q, want %q", tc.at, got, tc.want)
		}
		got := c.note(now)
		if (got != "") != tc.note {
			t.Errorf("at %s: note %q, want shown=%v", tc.at, got, tc.note)
		}
		if tc.note && !strings.Contains(got, "about 6 minutes left in this turn: leave the work in a state the next turn can continue from, and say where you are.") {
			t.Errorf("note = %q", got)
		}
	}
	// A short limit uses 3 minutes, which is more than 20%.
	short := clock{start: t0, deadline: t0.Add(10 * time.Minute)}
	if short.note(t0.Add(6*time.Minute)) != "" || short.note(t0.Add(7*time.Minute)) == "" {
		t.Error("a 10 minute limit should note at 3 minutes left, not before")
	}
	if (&clock{}).field(t0) != "" || (&clock{}).note(t0) != "" {
		t.Error("no limit should add nothing")
	}
}

func TestNoteAfterTheDeadlineSaysTheLimitWasReached(t *testing.T) {
	t0 := time.Now()
	c := clock{start: t0, deadline: t0.Add(30 * time.Minute)}
	got := c.note(t0.Add(31 * time.Minute))
	if !strings.Contains(got, "the time limit for this turn has been reached") || strings.Contains(got, "about") {
		t.Errorf("note = %q", got)
	}
	if c.note(t0.Add(32*time.Minute)) != "" {
		t.Error("the note came twice")
	}
}

func TestUsageReportsTheClampedTimeout(t *testing.T) {
	t0 := time.Now()
	c := clock{start: t0, deadline: t0.Add(time.Hour)}
	got := c.usage(t0, 1<<62, t0.Add(time.Second))
	if !strings.Contains(got, "timeout_s 86400 reached") {
		t.Errorf("a huge timeout should report the cap, got %q", got)
	}
	if c.usage(t0, 0, t0.Add(time.Second)) != "" {
		t.Error("a timeout of 0 runs as 1 second and ends before the limit")
	}
}

func TestFooterWithoutLimitIsUnchanged(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}},
		fakellm.Step{Text: "done"},
	)
	s := newSession(t, f)
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	last := f.Messages(1)[2]
	if strings.Contains(last, "left") || strings.Contains(last, "[harness] about") || res.LimitNoteShown {
		t.Errorf("no limit, but results say: %s", last)
	}
	if !strings.Contains(last, "min elapsed") {
		t.Errorf("footer missing: %s", last)
	}
}

func TestFooterShowsTimeLeftAndNotesOnce(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}},
		fakellm.Step{Commands: []string{"echo b"}},
		fakellm.Step{Text: "done"},
	)
	s := newSession(t, f)
	var footers []string
	res, err := s.Prompt(context.Background(), "go", nil, Events{
		Deadline: time.Now().Add(2 * time.Minute),
		Step:     func(footer string) { footers = append(footers, footer) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(footers) != 2 || !strings.HasSuffix(footers[0], " | 2 min left") || !strings.HasSuffix(footers[1], " | 2 min left") {
		t.Errorf("footers = %q", footers)
	}
	first, second := f.Messages(1)[2], f.Messages(2)[4]
	if !strings.Contains(first, "[harness] about 2 minutes left in this turn:") {
		t.Errorf("first results lack the note: %s", first)
	}
	if strings.Contains(second, "[harness] about") {
		t.Errorf("the note came twice: %s", second)
	}
	if !res.LimitNoteShown {
		t.Error("LimitNoteShown = false")
	}
	// The next prompt without a limit starts clean.
	if s.clk.known() {
		t.Error("the limit outlived its prompt")
	}
}

func TestLongTimeoutPastTheDeadlineSaysHowMuchWasUsed(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}},
		fakellm.Step{Text: "done"},
	)
	s := newSession(t, f) // the default timeout is 20 s
	if _, err := s.Prompt(context.Background(), "go", nil, Events{Deadline: time.Now().Add(10 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if got := f.Messages(1)[2]; !strings.Contains(got, "timeout_s 20 reached past this turn's time limit. The command took") {
		t.Errorf("result lacks the line: %s", got)
	}
	f2 := fakellm.New(t, fakellm.Step{Commands: []string{"echo a"}}, fakellm.Step{Text: "done"})
	s2 := newSession(t, f2)
	if _, err := s2.Prompt(context.Background(), "go", nil, Events{Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := f2.Messages(1)[2]; strings.Contains(got, "time limit") {
		t.Errorf("a command inside the limit got the line: %s", got)
	}
}
