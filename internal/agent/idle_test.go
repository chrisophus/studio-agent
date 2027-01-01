package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// idleSession has ten turns behind it, a context of ctx tokens and a last
// model call ago ago. p is the decision model's answer to "does the request
// continue the work"; a negative p makes it fail.
func idleSession(t *testing.T, ctx int64, ago time.Duration, p float64) (*Session, *fakellm.Model, *fakellm.Decisions) {
	t.Helper()
	script := append(driverScript(10),
		fakellm.Step{Text: "done", Usage: ctxUsage(1100)},
		fakellm.Step{Text: "IDLE-NOTES", Usage: &fakellm.Usage{In: 500, Out: 20}})
	f := fakellm.New(t, script...)
	d := fakellm.NewDecisions(t, map[string]float64{"continues": p, "task": 0.9})
	if p < 0 {
		d.Fail(500)
	}
	cfg := guidedConfig(t, f, nil, d)
	cfg.Decision.Checks = []config.Check{}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "first job", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	s.Meta.Context = ctx
	s.Meta.LastCallAt = time.Now().Add(-ago)
	return s, f, d
}

func TestCompactIdleTable(t *testing.T) {
	coldSummaries(t)
	const cold, warm = 10 * time.Minute, time.Minute
	for _, c := range []struct {
		name   string
		ctx    int64
		ago    time.Duration
		p      float64
		reason string // empty: no compaction
		turns  int
		asked  bool
	}{
		{"cold, other topic", 160_000, cold, 0.1, "topic", 2, true},
		{"cold, other topic, small", 140_000, cold, 0.1, "", 0, false},
		{"cold, same topic, big", 160_000, cold, 0.9, "idle", 6, true},
		{"cold, same topic, small", 140_000, cold, 0.9, "", 0, false},
		{"warm, other topic", 160_000, warm, 0.1, "topic", 2, true},
		{"warm, other topic, small", 140_000, warm, 0.1, "", 0, false},
		{"warm, same topic", 160_000, warm, 0.9, "", 0, true},
		{"cold, model down, big", 160_000, cold, -1, "idle", 6, true},
		{"cold, model down, small", 140_000, cold, -1, "", 0, false},
		{"warm, model down", 160_000, warm, -1, "", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, d := idleSession(t, c.ctx, c.ago, c.p)
			s.cfg.ContextLimit = 1_000_000
			before, reqs := len(s.messages), f.Requests()
			var statuses []string
			s.compactIdle(context.Background(), "now fix the parser", Events{Status: func(st string) { statuses = append(statuses, st) }})
			if inputs, _ := d.Calls(); (len(inputs) > 0) != c.asked {
				t.Errorf("decision calls = %d, asked want %v", len(inputs), c.asked)
			}
			// The person is told what the agent does before the prompt's
			// first reply, and that it ended.
			var want []string
			if c.asked {
				want = append(want, "checking context", "")
			}
			if c.reason != "" {
				want = append(want, "compacting context", "")
			}
			if strings.Join(statuses, "|") != strings.Join(want, "|") {
				t.Errorf("statuses %q, want %q", statuses, want)
			}
			var ev *Event
			events, _ := ReadEvents(s.Dir)
			for i := range events {
				if events[i].Type == "compact" {
					ev = &events[i]
				}
			}
			if c.reason == "" {
				if len(s.messages) != before || f.Requests() != reqs || s.Meta.Compactions != 0 {
					t.Errorf("compacted: %d of %d messages, %d requests", len(s.messages), before, f.Requests()-reqs)
				}
				return
			}
			if s.Meta.Compactions != 1 || len(s.messages) >= before || ev == nil || ev.Reason != c.reason || ev.TurnsKept != c.turns {
				t.Fatalf("compactions %d, %d of %d messages, event %+v", s.Meta.Compactions, len(s.messages), before, ev)
			}
			if req := f.System(f.Requests() - 1); !strings.Contains(req, "now fix the parser") {
				t.Errorf("summary request lacks the new request: %s", req)
			}
			if _, err := os.Stat(filepath.Join(s.Dir, "edits", leftPad(s.Meta.Turn)+"-compact1.json")); err != nil {
				t.Errorf("conversation not saved: %v", err)
			}
			if s.idleKeep != 0 {
				t.Errorf("idleKeep left at %d", s.idleKeep)
			}
		})
	}
}

func TestCompactIdleOffAndFirstPrompt(t *testing.T) {
	s, f, d := idleSession(t, 160_000, 10*time.Minute, 0.1)
	s.cfg.NoIdleCompact = true
	s.compactIdle(context.Background(), "other", Events{})
	s.cfg.NoIdleCompact = false
	s.Meta.LastCallAt = time.Time{}
	s.compactIdle(context.Background(), "other", Events{})
	if inputs, _ := d.Calls(); len(inputs) != 0 || s.Meta.Compactions != 0 || f.Requests() != 11 {
		t.Errorf("acted: %d decision calls, %d compactions", len(inputs), s.Meta.Compactions)
	}
}

func TestCompactIdleDecisionInputHasTheAgentsLastReply(t *testing.T) {
	s, _, d := idleSession(t, 160_000, 10*time.Minute, 0.1)
	s.compactIdle(context.Background(), "file them with the agent label", Events{})
	inputs, _ := d.Calls()
	if len(inputs) != 1 {
		t.Fatalf("decision calls = %d", len(inputs))
	}
	in := inputs[0]
	if !strings.HasPrefix(in, "New request:\nfile them with the agent label") ||
		!strings.Contains(in, "USER: first job") || !strings.Contains(in, "ASSISTANT: done") ||
		!strings.Contains(in, "COMMAND: echo step10") || !strings.Contains(in, "RESULT") || strings.Contains(in, "[harness]") {
		t.Errorf("decision input: %s", in)
	}
	if strings.Index(in, "COMMAND: echo step1\n") > strings.Index(in, "ASSISTANT: done") {
		t.Errorf("conversation is not oldest first: %s", in)
	}
}

func TestRelatedInputStaysUnderTheCap(t *testing.T) {
	s, _, _ := idleSession(t, 25_000, 10*time.Minute, 0.1)
	for i := 0; i < 400; i++ {
		s.messages = append(s.messages, s.client.UserMessage("question "+itoa(i)+" "+strings.Repeat("word ", 700), nil))
	}
	qs := []decide.Question{{Name: "continues", Ask: relatedQuestion}, {Name: "task", Ask: taskQuestion}}
	in := s.relatedInput(strings.Repeat("request ", 1000), qs)
	if len(in) > decide.InputBytes(qs) {
		t.Errorf("input is %d bytes, over %d", len(in), decide.InputBytes(qs))
	}
	if !strings.Contains(in, "question 399") || strings.Contains(in, "question 0 ") {
		t.Error("input is not the newest part of the conversation")
	}
}

func TestNewestEntries(t *testing.T) {
	got := newestEntries([]string{"aaaa", "bbbb", "cc"}, 7)
	if strings.Join(got, "") != "bbbbcc" {
		t.Errorf("got %q", got)
	}
	if got := newestEntries([]string{"a", "long entry"}, 3); len(got) != 1 || got[0] != "long entry" {
		t.Errorf("latest entry dropped: %q", got)
	}
}

func TestCompactIdleSkipsQuestionWithNothingToCut(t *testing.T) {
	s, _, d := idleSession(t, 160_000, 10*time.Minute, 0.9)
	// Keep only the last three turns' messages.
	var turns []int
	for i, m := range s.messages {
		if strings.Contains(string(m), `"assistant"`) {
			turns = append(turns, i)
		}
	}
	s.messages = s.messages[turns[len(turns)-2]-1:]
	s.compactIdle(context.Background(), "and the lexer too", Events{})
	if inputs, _ := d.Calls(); len(inputs) != 0 || s.Meta.Compactions != 0 {
		t.Errorf("%d decision calls, %d compactions", len(inputs), s.Meta.Compactions)
	}
}

func TestCompactIdleRelatedWithFewTurnsDoesNothing(t *testing.T) {
	s, f, _ := idleSession(t, 160_000, 10*time.Minute, 0.9)
	var turns []int
	for i, m := range s.messages {
		if strings.Contains(string(m), `"assistant"`) {
			turns = append(turns, i)
		}
	}
	s.messages = s.messages[turns[len(turns)-4]-1:]
	reqs := f.Requests()
	s.compactIdle(context.Background(), "and the lexer too", Events{})
	events, _ := ReadEvents(s.Dir)
	for _, e := range events {
		if e.Type == "idle_compact" {
			t.Errorf("idle_compact logged: %+v", e)
		}
	}
	if s.Meta.Compactions != 0 || f.Requests() != reqs {
		t.Errorf("compacted")
	}
}

// A turn the harness starts is not a change of topic: the decision model is
// not asked, and only the cold-cache path for a related request can compact.
func TestCompactIdleHarnessTurnIsRelated(t *testing.T) {
	coldSummaries(t)
	const wake = "[harness] A background job has news."
	s, f, d := idleSession(t, 140_000, 10*time.Minute, 0.1)
	before, reqs := len(s.messages), f.Requests()
	s.compactIdle(context.Background(), wake, Events{})
	if inputs, _ := d.Calls(); len(inputs) != 0 || s.Meta.Compactions != 0 || len(s.messages) != before || f.Requests() != reqs {
		t.Errorf("at 140k: %d decision calls, %d compactions", len(inputs), s.Meta.Compactions)
	}

	s, f, d = idleSession(t, 160_000, 10*time.Minute, 0.1)
	s.cfg.ContextLimit = 1_000_000
	s.compactIdle(context.Background(), "[harness] Background jobs:\njob 1 exited with code 0", Events{})
	var ev *Event
	events, _ := ReadEvents(s.Dir)
	for i := range events {
		if events[i].Type == "compact" {
			ev = &events[i]
		}
	}
	if inputs, _ := d.Calls(); len(inputs) != 0 {
		t.Errorf("at 160k: %d decision calls", len(inputs))
	}
	if s.Meta.Compactions != 1 || ev == nil || ev.Reason != "idle" || ev.TurnsKept != 6 {
		t.Fatalf("at 160k: compactions %d, event %+v", s.Meta.Compactions, ev)
	}
	if req := f.System(f.Requests() - 1); !strings.Contains(req, "job 1 exited with code 0") {
		t.Errorf("summary request lacks the job notice: %s", req)
	}
}

// A request that asks for no work (a greeting, a test message) does not
// compact as a change of topic, though it is unrelated; with a cold, large
// cache it is treated like a related request.
func TestCompactIdleTrivialMessageIsNotATopic(t *testing.T) {
	coldSummaries(t)
	for _, c := range []struct {
		name   string
		ctx    int64
		ago    time.Duration
		reason string
	}{
		{"warm", 160_000, time.Minute, ""},
		{"cold, small", 140_000, 10 * time.Minute, ""},
		{"cold, big", 160_000, 10 * time.Minute, "idle"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := idleSession(t, c.ctx, c.ago, 0.01)
			d.P["task"] = 0.05
			s.cfg.ContextLimit = 1_000_000
			s.compactIdle(context.Background(), "hello, this is a test message", Events{})
			events, _ := ReadEvents(s.Dir)
			got := ""
			for _, e := range events {
				if e.Type == "compact" {
					got = e.Reason
				}
			}
			if got != c.reason {
				t.Errorf("compact reason %q, want %q", got, c.reason)
			}
		})
	}
}
